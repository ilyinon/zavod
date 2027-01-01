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
	{"lease", "Lease действует строго до expires, продлевать может только владелец.", "Renew(now,expires,actor,owner int)bool", "return now<expires", "return actor==owner && now<expires", "!Renew(3,4,1,2)"},
	{"queue", "Отменённая задача не запускается, даже когда есть свободный слот.", "Start(free,cancelled bool)bool", "return free", "return free&&!cancelled", "!Start(true,true)"},
	{"outbox", "Подтверждать событие можно после фиксации транзакции и доставки.", "Ack(committed,sent bool)bool", "return sent", "return sent&&committed", "!Ack(false,true)"},
	{"dedup", "Применить только строго более новую версию события.", "Apply(current,next int)bool", "return next>=current", "return next>current", "!Apply(3,3)"},
	{"backoff", "Удвой неотрицательную задержку с насыщением по пределу без переполнения.", "Delay(last,limit uint64)uint64", "return min(2*last,limit)", "if last>limit/2{return limit};return last*2", "Delay(1<<63,15)==15"},
	{"nil", "Для nil верни -1, иначе значение по указателю.", "Read(p *int)int", "if p==nil{return 0};return *p", "if p==nil{return -1};return *p", "Read(nil)==-1"},
	{"window", "Окно включает начало и исключает конец.", "Within(t,start,end int)bool", "return start<t&&t<end", "return start<=t&&t<end", "Within(2,2,4)"},
	{"rollback", "Откат выполняется только для открытой транзакции без успешного коммита.", "Rollback(open,committed bool)bool", "return !committed", "return open&&!committed", "!Rollback(false,false)"},
	{"lock", "Выбери первый незаблокированный элемент, при отсутствии верни -1.", "Pick(locked []bool)int", "for i,b:=range locked{if !b{return i}};return 0", "for i,b:=range locked{if !b{return i}};return -1", "Pick([]bool{true})==-1"},
	{"history", "Для старой истории с версией -1 сохрани прежнюю ветку. Новая включается с версии 1.", "NewPath(v int)bool", "return v!=0", "return v>=1", "!NewPath(-1)"},
	{"signal", "Сигнал принимается для открытой попытки с совпадающим идентификатором.", "Accept(open bool,id,run string)bool", "return id==run", "return open&&id==run", "!Accept(false,\"x\",\"x\")"},
	{"retry", "Повторить временный сбой только при активном контексте.", "Again(temporary,canceled bool)bool", "return temporary", "return temporary&&!canceled", "!Again(true,true)"},
	{"capacity", "Число доступных слотов не может стать отрицательным. Входы неотрицательны.", "Free(limit,used int)int", "return limit-used", "return max(0,limit-used)", "Free(1,3)==0"},
	{"batch", "Пустой batch не считается завершённым. Иначе все задачи должны быть готовы.", "Done(states []bool)bool", "for _,s:=range states{if !s{return false}};return true", "for _,s:=range states{if !s{return false}};return len(states)>0", "!Done(nil)"},
	{"ordering", "При равном приоритете выбери меньший ID, иначе больший приоритет.", "Earlier(a,b,id,other int)bool", "return a>b", "return a>b||a==b&&id<other", "Earlier(3,3,1,2)"},
	{"duration", "Время обработки без ожидания, минимум ноль. Значения неотрицательные.", "Active(elapsed,wait int)int", "return elapsed-wait", "return max(0,elapsed-wait)", "Active(2,3)==0"},
	{"status", "Успех для HTTP кодов 200–299 включительно.", "Success(code int)bool", "return code>=200&&code<=300", "return code>=200&&code<300", "!Success(300)"},
	{"revision", "Измени версию ровно на единицу только при изменении содержимого.", "Advance(v int,changed bool)int", "return v+1", "if changed{return v+1};return v", "Advance(1,false)==1"},
	{"checkpoint", "Возвращай наибольший зафиксированный offset, он не убывает.", "Offset(current,incoming int)int", "return incoming", "return max(current,incoming)", "Offset(4,2)==4"},
	{"quorum", "Кворум требует строго больше половины голосов при положительном total.", "Quorum(votes,total int)bool", "return votes>=total/2", "return votes>total/2", "!Quorum(2,4)"},
	{"replay", "Верни true, только если активную попытку нужно отменить. Повтор уже принятого запроса не отменяет активную попытку. Новая отмена останавливает активную попытку.", "Cancel(active, replay bool) bool", "return active", "return active && !replay", "!Cancel(true,true)"},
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
