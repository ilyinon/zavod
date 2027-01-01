package review

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reviewloop/internal/contract"
)

func put(t *testing.T, root, name, data string) {
	t.Helper()
	file := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryAndGoContext(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "review_correctness/SKILL.md", "custom rules")
	skills, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range contract.Roles {
		if skills[role] == "" {
			t.Fatal(role)
		}
	}
	put(t, dir, "head/go.mod", "module local\nrequire go.temporal.io/sdk v1.1.1")
	put(t, dir, "base/update.go", "package test\nfunc Same(){}\nfunc Update(){Same()}")
	put(t, dir, "head/update.go", "package test\nimport _ \"go.temporal.io/sdk/workflow\"\nfunc Same(){}\nfunc Update(){}")
	put(t, dir, "head/call.go", "package test\ntype X interface{ Update() }\nfunc Run(){Update()}")
	put(t, dir, "head/update_test.go", "package test\nfunc TestUpdate(){Update()}")
	put(t, dir, "base/removed.go", "package test\nfunc Old(){}")
	c, err := Build(dir, []string{"update.go", "removed.go"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Declarations) != 3 || c.Anchors["head/update.go"].Symbol != "Update" {
		t.Fatalf("unchanged declaration included: %+v", c)
	}
	if len(c.Callers) != 1 || len(c.Interfaces) != 1 || len(c.Tests) != 1 || len(c.Required) != 2 || c.Required[0] != "base/removed.go" {
		t.Fatalf("index: %+v", c)
	}
	prompt := skills.Prompt(skills.Select("review_correctness", c.Signals))
	if !strings.Contains(prompt, "custom rules") || !strings.Contains(prompt, "# temporal") || !strings.Contains(prompt, "# go") {
		t.Fatal(prompt)
	}
	if strings.Contains(c.Prompt("review_minimalism"), "update_test.go") || !strings.Contains(c.Prompt("review_correctness"), "update_test.go") {
		t.Fatal("role context not selected")
	}
	put(t, dir, "head/icon", "PNG\x00")
	mixed, err := Build(dir, []string{"update.go", "icon"}, false)
	if err != nil || !mixed.Partial || len(mixed.Required) != 2 || mixed.Required[0] != "artifacts/diff.patch" {
		t.Fatalf("mixed diff coverage: %+v %v", mixed, err)
	}
	put(t, dir, "author/SKILL.md", "   ")
	if _, err = Load(dir); err == nil {
		t.Fatal("empty override accepted")
	}
}

func TestProofRejectsMissingOrFabricatedCoverage(t *testing.T) {
	root := t.TempDir()
	put(t, root, "head/file.go", "package x\nfunc Apply(){}\n// Phantom")
	good := contract.Ref{Path: "head/file.go", Line: 2, Symbol: "Apply"}
	c := Context{Required: []string{"head/file.go"}}
	role := "review_correctness"
	r := Report{Complete: true}
	encode := func() []byte { data, _ := json.Marshal(r); return data }
	if Validate(role, encode()) == nil {
		t.Fatal("empty report accepted")
	}
	for _, name := range Categories[role] {
		r.Checks = append(r.Checks, Check{Name: name, Reason: "concrete explanation", Status: "passed", Refs: []contract.Ref{good}})
	}
	if err := Validate(role, encode()); err != nil {
		t.Fatal(err)
	}
	if err := Verify(root, c, role, encode()); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []contract.Ref{{Path: "../outside", Line: 1}, {Path: "head/missing", Line: 1}, {Path: good.Path, Line: 3, Symbol: "Phantom"}, {Path: good.Path, Line: 44}} {
		r.Checks[0].Refs[0] = bad
		if Verify(root, c, role, encode()) == nil {
			t.Fatal("accepted", bad)
		}
	}
	r.Checks[0].Refs[0] = good
	if Verify(root, Context{Required: []string{"head/other.go"}}, role, encode()) == nil {
		t.Fatal("omitted changed file accepted")
	}
	for _, status := range []string{"insufficient_evidence", "failed"} {
		r.Checks[0].Status = status
		if Validate(role, encode()) == nil {
			t.Fatal(status)
		}
	}
	r.Checks[0].Status = "passed"
	r.Findings = []contract.Finding{{Check: "requirements", Evidence: "a real finding"}}
	if Validate(role, encode()) == nil {
		t.Fatal("passed finding accepted")
	}
}

func TestAdjudicationReclassifies(t *testing.T) {
	f := contract.Finding{Origin: "preexisting_unrelated", Severity: "minor"}
	d := contract.Decision{Origin: "introduced", Verdict: "confirmed", Severity: "major"}
	if !contract.ReviewStandard.Blocks(f, d) {
		t.Fatal("arbiter classification ignored")
	}
	d.Origin = "preexisting_unrelated"
	if contract.ReviewStrict.Blocks(f, d) {
		t.Fatal("unrelated finding blocked")
	}
	d.Refs = []contract.Ref{{Path: "head/new.go", Line: 1}}
	d.FindingID = "a"
	d.Counterargument = "contrary evidence"
	d.Evidence = "found evidence"
	data, _ := json.Marshal(Report{Decisions: []contract.Decision{d}})
	if Validate("adjudicator", data) == nil {
		t.Fatal("no base evidence")
	}
}
