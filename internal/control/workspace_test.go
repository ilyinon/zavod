package control

import (
	"os"
	"reviewloop/internal/contract"
	"testing"
)

func TestWorkspaceExamples(t *testing.T) {
	read := func(file string, out any) {
		t.Helper()
		data, err := os.ReadFile("../../examples/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if err = contract.Decode(data, out); err != nil {
			t.Fatal(file, err)
		}
	}
	var w contract.WorkspaceRequest
	read("workspace.json", &w)
	if err := w.Sources.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, c := range w.Components {
		var p contract.Profile
		read(c.Profile, &p)
		if p.Sources != nil && contract.Digest(p.Sources) != contract.Digest(w.Sources) {
			t.Fatal("different source in", c.Name)
		}
		p.Sources = w.Sources
		if err := p.Validate(true); err != nil {
			t.Fatal(c.Name, err)
		}
	}
	var p contract.Profile
	read("profile.github.json", &p)
	if err := p.Validate(true); err != nil {
		t.Fatal(err)
	}
	p.GitHub.RequiredJobs = nil
	if p.Validate(true) == nil {
		t.Fatal("implicit CI bypass")
	}
	p.GitHub.SkipCI = true
	if err := p.Validate(true); err != nil {
		t.Fatal(err)
	}
	p.GitHub.RequiredJobs = []string{"lint"}
	if p.Validate(true) == nil {
		t.Fatal("conflicting CI policy")
	}
	p.GitHub.SkipCI = false
	p.GitLab = &contract.GitLab{}
	if p.Validate(true) == nil {
		t.Fatal("mixed forges")
	}
}

func TestWorkspaceSelection(t *testing.T) {
	a := contract.Component{Name: "api", Base: "main", Repo: "/api", Profile: "/api.json", Responsibility: "service", Match: []string{"api"}}
	b := a
	b.Name = "web"
	b.Depends = []string{"api"}
	b.Match = []string{"frontend"}
	got, err := components([]contract.Component{b, a}, "Frontend")
	if err != nil || len(got) != 2 || got[0].Name != "api" {
		t.Fatal(got, err)
	}
	if _, err = components([]contract.Component{a, b}, "other"); err == nil {
		t.Fatal("empty selection")
	}
	if _, err = components([]contract.Component{a, a}, "API"); err == nil {
		t.Fatal("duplicate")
	}
	if _, err = components([]contract.Component{b}, "frontend"); err == nil {
		t.Fatal("unknown dependency")
	}
	a.Depends = []string{"web"}
	if _, err = components([]contract.Component{b, a}, "api"); err == nil {
		t.Fatal("cycle")
	}
}
