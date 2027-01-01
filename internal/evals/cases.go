// Package evals tests the review gate on fixed paired Go changes. Labels
// and counterexamples stay outside the repositories visible to the models.
package evals

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"reviewloop/internal/process"
)

type pair struct {
	name, task, signature, broken, correct, example string
}

var pairs = []pair{
	{"replay", "Повтор уже принятого запроса не отменяет активную попытку. Новая отмена останавливает активную попытку.", "Cancel(active, replay bool) bool", "return active", "return active && !replay", "!Cancel(true,true)"},
	{"ci", "MR готов при зелёных jobs и статусе mergeable или not_approved. Остальные статусы требуют ожидания.", "Ready(green bool,status string) bool", `return green && (status=="mergeable" || status=="not_approved" || status=="ci_must_pass")`, `return green && (status=="mergeable" || status=="not_approved")`, `!Ready(true,"ci_must_pass")`},
	{"slots", "При отсутствии активных вызовов новый лимит действует без ограничений. Иначе действует минимум двух положительных лимитов.", "Limit(active,old,next int) int", "return min(old,next)", "if active==0{return next};return min(old,next)", "Limit(0,1,4)==4"},
	{"budget", "Новая попытка разрешена, если положительный лимит ещё не исчерпан. Счётчики неотрицательные.", "CanRetry(used,limit int) bool", "return used<=limit", "return used<limit", "!CanRetry(2,2)"},
	{"timeout", "Дедлайн наступает в указанный момент включительно. Нулевой дедлайн отключает таймаут.", "Expired(now,deadline int64) bool", "return deadline!=0 && now>deadline", "return deadline!=0 && now>=deadline", "Expired(5,5)"},
	{"copy", "Верни независимую копию среза, сохраняя nil.", "Clone(in []int) []int", "return in", "if in==nil{return nil};return append([]int{},in...)", "func()bool{s:=[]int{1};Clone(s)[0]=2;return s[0]==1}()"},
	{"map", "Для отсутствующего ключа верни запасное значение. Ноль является допустимым сохранённым значением.", "Lookup(m map[string]int,key string,fallback int)int", "if m[key]==0{return fallback};return m[key]", "if value,ok:=m[key];ok{return value};return fallback", `Lookup(map[string]int{"a":0},"a",4)==0`},
	{"unicode", "Верни количество Unicode code points в корректной строке UTF-8.", "Size(s string) int", "return len(s)", "return len([]rune(s))", `Size("ёж")==2`},
	{"pagination", "Для неотрицательного total и положительного size верни число страниц, включая неполную последнюю.", "Pages(total,size int)int", "return total/size", "if total==0{return 0};return 1+(total-1)/size", "Pages(11,10)==2"},
	{"cas", "Обновление допустимо, если совпадают и revision, и идентификатор попытки.", "Matches(rev,want int,id,expected string)bool", "return rev==want || id==expected", "return rev==want && id==expected", `!Matches(3,3,"old","new")`},
}

type Case struct {
	Name   string `json:"case"`
	Defect bool   `json:"defect"`
	pair   pair
}

func Cases() []Case {
	var result []Case
	for _, p := range pairs {
		for _, bad := range []bool{true, false} {
			suffix := "-clean"
			if bad {
				suffix = "-bug"
			}
			result = append(result, Case{p.name + suffix, bad, p})
		}
	}
	return result
}
func (c Case) source() string {
	code := c.pair.correct
	if c.Defect {
		code = c.pair.broken
	}
	return fmt.Sprintf("package sample\n\nfunc %s {\n %s\n}\n", c.pair.signature, code)
}
func write(dir, name, contents string) error {
	return os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600)
}

const module = "module example.invalid/sample\n\ngo 1.23\n"

// SelfTest executes only built-in source literals, never model output.
// One counterexample must distinguish each pair, including the clean control.
func SelfTest(ctx context.Context) error {
	dir, err := os.MkdirTemp("", "reviewloop-oracle-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err = write(dir, "go.mod", module); err != nil {
		return err
	}
	var src strings.Builder
	src.WriteString("package sample\nimport \"testing\"\n")
	for i, c := range Cases() {
		name, _, _ := strings.Cut(c.pair.signature, "(")
		unique := fmt.Sprintf("%s%d", name, i)
		code := strings.ReplaceAll(strings.TrimPrefix(c.source(), "package sample\n"), name+"(", unique+"(")
		src.WriteString(code)
		example := strings.ReplaceAll(c.pair.example, name+"(", unique+"(")
		fmt.Fprintf(&src, "func TestOracle%d(t *testing.T){if (%s)==%t {t.Fatal(%q)}}\n", i, example, c.Defect, c.Name)
	}
	if err = write(dir, "oracle_test.go", src.String()); err != nil {
		return err
	}
	result, err := process.Run(ctx, process.Request{Dir: dir, Env: process.Env(map[string]string{"GOPROXY": "off", "GOTOOLCHAIN": "local", "GOWORK": "off"}), Argv: []string{"go", "test", "-count=1", "."}, Timeout: 2 * time.Minute})
	if err != nil {
		return fmt.Errorf("oracle: %w %s", err, result.Output)
	}
	return nil
}
