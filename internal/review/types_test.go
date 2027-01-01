package review

import (
	"strings"
	"testing"
)

func TestTypeIdentity(t *testing.T) {
	root := t.TempDir()
	put(t, root, "head/go.mod", "module app\n")
	const api = "package svc\ntype A struct{}\ntype B struct{}\ntype Factory interface{ Create() int }\nfunc(A)Create()int{return 2}\nfunc(B)Create()int{return 1}\n"
	put(t, root, "head/svc/service.go", api)
	put(t, root, "base/svc/service.go", strings.Replace(api, "return 2", "return 0", 1))
	put(t, root, "head/client/use.go", "package client\nimport \"app/svc\"\nfunc use(){svc.A{}.Create()\nsvc.B{}.Create()}\n")
	put(t, root, "head/client/use_test.go", "package client\nimport \"app/svc\"\nfunc testUse(){svc.A{}.Create()}\n")
	c, err := Build(root, []string{"svc/service.go"}, false)
	if err != nil || len(c.Dependents) != 1 || len(c.Implementations) != 1 || len(c.Resolved) != 2 || len(c.Tests) != 1 || len(c.Callers) != 1 || !strings.Contains(c.Callers[0], ":3 ") {
		t.Fatal(c, err)
	}
	put(t, root, "head/client/missing.go", "package client\nimport _ \"external.invalid/lost\"")
	c, err = Build(root, []string{"svc/service.go"}, false)
	if err != nil || !c.TypePartial || len(c.Callers) < 1 {
		t.Fatal(c, err)
	}
}
