package review

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"reviewloop/internal/contract"
)

var Categories = map[string][]string{
	"review_correctness":   {"requirements", "failure_paths", "concurrency"},
	"review_compatibility": {"consumers", "migration"},
	"review_minimalism":    {"scope", "reuse"},
	"review_consistency":   {"boundaries", "conventions"},
}

type Check struct {
	Name   string         `json:"name"`
	Status string         `json:"status"`
	Reason string         `json:"reason"`
	Refs   []contract.Ref `json:"refs"`
}
type Report struct {
	Complete  bool                `json:"complete"`
	Checks    []Check             `json:"checks"`
	Findings  []contract.Finding  `json:"findings"`
	Decisions []contract.Decision `json:"decisions"`
}

func substantive(s string) bool { return len([]rune(strings.TrimSpace(s))) >= 12 }

// Validate structure independently of the snapshot, including provider-only callers.
func Validate(role string, data []byte) error {
	var report Report
	if err := json.Unmarshal(data, &report); err != nil {
		return err
	}
	if role == "adjudicator" {
		seen := map[string]bool{}
		for _, d := range report.Decisions {
			if seen[d.FindingID] || !substantive(d.Evidence) || !substantive(d.Counterargument) || len(d.Refs) == 0 {
				return fmt.Errorf("неполное или повторное решение %s", d.FindingID)
			}
			seen[d.FindingID] = true
			if d.Verdict == "minor" && d.Severity != "minor" || d.Verdict == "confirmed" && d.Severity != "major" {
				return fmt.Errorf("verdict и severity не согласованы")
			}
			if d.Origin == "preexisting_unrelated" {
				base := false
				for _, ref := range d.Refs {
					base = base || strings.HasPrefix(ref.Path, "base/")
				}
				if !base {
					return fmt.Errorf("для preexisting_unrelated нужна ссылка на base")
				}
			}
		}
		return nil
	}
	categories := Categories[role]
	if len(report.Checks) != len(categories) {
		return fmt.Errorf("обязательные проверки %v", categories)
	}
	statuses := map[string]string{}
	unresolved := false
	for _, c := range report.Checks {
		if statuses[c.Name] != "" || !substantive(c.Reason) || len(c.Refs) == 0 {
			return fmt.Errorf("нужны уникальная проверка, обоснование и ссылки: %s", c.Name)
		}
		statuses[c.Name] = c.Status
		unresolved = unresolved || c.Status == "insufficient_evidence"
	}
	failed := map[string]bool{}
	for _, f := range report.Findings {
		if statuses[f.Check] != "failed" || !substantive(f.Evidence) {
			return fmt.Errorf("замечание требует failed и доказательства")
		}
		failed[f.Check] = true
	}
	applicable := false
	for _, name := range categories {
		status := statuses[name]
		if status == "" || status == "failed" && !failed[name] {
			return fmt.Errorf("нет проверки или замечания для %s", name)
		}
		applicable = applicable || status == "passed" || status == "failed"
	}
	if report.Complete && (unresolved || !applicable) {
		return fmt.Errorf("нет достаточного покрытия")
	}
	return nil
}

func location(ref contract.Ref) string { return ref.Path + ":" + strconv.Itoa(ref.Line) }

// Verify checks references against a controller-owned copy of the exact Git trees,
// separate from each model's working snapshot.
func Verify(root string, c Context, role string, data []byte) error {
	var report Report
	if err := json.Unmarshal(data, &report); err != nil {
		return err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	covered := map[string]bool{}
	anchors := map[string]bool{}
	lines := map[string][][]byte{}
	verify := func(ref contract.Ref) error {
		p := ref.Path
		if !fs.ValidPath(p) || !(strings.HasPrefix(p, "head/") || strings.HasPrefix(p, "base/") || p == "artifacts/plan.md" || p == "artifacts/diff.patch" || p == "artifacts/task.md") {
			return fmt.Errorf("неверный путь %s", p)
		}
		if lines[p] == nil {
			info, e := dir.Lstat(p)
			if e != nil || !info.Mode().IsRegular() || info.Size() > 32<<20 {
				return fmt.Errorf("нет файла %s в снимке", p)
			}
			b, e := dir.ReadFile(p)
			if e != nil {
				return e
			}
			lines[p] = bytes.Split(b, []byte("\n"))
		}
		if ref.Line < 1 || ref.Line > len(lines[p]) || len(bytes.TrimSpace(lines[p][ref.Line-1])) == 0 {
			return fmt.Errorf("нет непустой строки %s", location(ref))
		}
		if ref.Symbol != "" {
			if !strings.HasSuffix(p, ".go") {
				return fmt.Errorf("symbol только для Go")
			}
			var s scanner.Scanner
			src := bytes.Join(lines[p], []byte("\n"))
			set := token.NewFileSet()
			file := set.AddFile(p, -1, len(src))
			s.Init(file, src, func(token.Position, string) {}, 0)
			found := false
			for {
				pos, tok, lit := s.Scan()
				if tok == token.EOF || file.Line(pos) > ref.Line {
					break
				}
				if file.Line(pos) == ref.Line && tok == token.IDENT && lit == ref.Symbol {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("нет идентификатора %s в %s", ref.Symbol, location(ref))
			}
		}
		if ref == c.Anchors[p] {
			anchors[p] = true
		}
		covered[p] = true
		return nil
	}
	for _, d := range report.Decisions {
		for _, ref := range d.Refs {
			if err := verify(ref); err != nil {
				return err
			}
		}
	}
	if role == "adjudicator" {
		return nil
	}
	for _, check := range report.Checks {
		refs := map[string]bool{}
		for _, ref := range check.Refs {
			if err := verify(ref); err != nil {
				return err
			}
			refs[location(ref)] = true
		}
		for _, f := range report.Findings {
			if f.Check == check.Name && !refs[f.Location] {
				return fmt.Errorf("location %s не входит в refs проверки", f.Location)
			}
		}
	}
	if report.Complete {
		for _, p := range c.Required {
			if anchor, ok := c.Anchors[p]; ok && !anchors[p] {
				return fmt.Errorf("нет ссылки на изменённое объявление %s %s", location(anchor), anchor.Symbol)
			}
			if !covered[p] {
				return fmt.Errorf("ревью не покрывает %s", p)
			}
		}
	}
	return nil
}
