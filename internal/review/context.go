package review

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"sort"
	"strings"

	"reviewloop/internal/contract"
)

type Context struct {
	Resolved, Dependents, Implementations             []string
	TypePartial                                       bool
	Anchors                                           map[string]contract.Ref
	Required                                          []string
	Signals                                           Signals
	Declarations, Callers, Tests, Interfaces, Imports []string
	Partial                                           bool
}

func (c Context) Prompt(role string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Files in scope %q. Verify AST name matches. Partial index: %t.\n", c.Required, c.Partial)
	add := func(kind string, rows []string) {
		if len(rows) > 0 {
			fmt.Fprintf(&b, "%s: %s\n", kind, strings.Join(rows[:min(24, len(rows))], ", "))
		}
	}
	if role != "adjudicator" {
		fmt.Fprintln(&b, "Cover every file in scope in checks[].refs.")
		for _, file := range c.Required {
			if ref, ok := c.Anchors[file]; ok {
				fmt.Fprintf(&b, "Cite changed declaration %s:%d with symbol=%s.\n", ref.Path, ref.Line, ref.Symbol)
			}
		}
	}
	add("Changed declarations", c.Declarations)
	if c.TypePartial {
		fmt.Fprintln(&b, "Partial type information. Check unresolved matches manually.")
	}
	if role != "review_minimalism" && role != "review_consistency" {
		add("Resolved uses including tests", c.Resolved)
	}
	add("Dependent packages", c.Dependents)
	add("Interface implementations", c.Implementations)
	switch role {
	case "review_compatibility":
		add("Interfaces", c.Interfaces)
		add("Possible callers", c.Callers)
	case "review_consistency", "review_minimalism":
		add("Imports", c.Imports)
		add("Interfaces", c.Interfaces)
		add("Possible callers", c.Callers)
	default:
		add("Related tests", c.Tests)
		add("Possible callers", c.Callers)
		add("Interfaces", c.Interfaces)
	}
	return b.String()
}

// Build indexes immutable snapshots only. No module loading, build scripts or network.
func Build(root string, changed []string, plan bool) (Context, error) {
	c := Context{Anchors: map[string]contract.Ref{}}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return c, err
	}
	defer dir.Close()
	read := func(file string) []byte {
		info, err := dir.Lstat(file)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return nil
		}
		data, _ := dir.ReadFile(file)
		return data
	}
	if st, err := dir.Lstat("head/go.mod"); err == nil {
		c.Signals.GoModule = st.Mode().IsRegular()
	}
	if plan {
		c.Required = []string{"artifacts/plan.md"}
		return c, nil
	}
	files := map[string]bool{}
	names := map[string]bool{}
	for _, rel := range changed {
		if !fs.ValidPath(rel) || rel == "." {
			return c, fmt.Errorf("invalid changed path %q", rel)
		}
		c.Signals.Paths = append(c.Signals.Paths, rel)
		// Compare declaration contents, ignoring pure line shifts. Names only
		// suggest callers; overloaded method names may refer to other types.
		type decl struct {
			ref contract.Ref
			key string
		}
		var decls []decl
		sides := map[string]string{}
		for _, side := range []string{"head", "base"} {
			file := side + "/" + rel
			data := read(file)
			if len(data) == 0 || strings.ContainsRune(string(data), 0) || strings.TrimSpace(string(data)) == "" {
				continue
			}
			if !files[rel] {
				c.Required = append(c.Required, file)
				files[rel] = true
			}
			if !strings.HasSuffix(file, ".go") {
				continue
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, file, data, parser.SkipObjectResolution)
			if err != nil {
				c.Partial = true
				continue
			}
			c.Signals.inspectGo(f, file)
			for _, imp := range f.Imports {
				c.Imports = append(c.Imports, imp.Path.Value)
			}
			for _, d := range f.Decls {
				record := func(id *ast.Ident) {
					if id.Name == "_" || id.Name == "init" {
						return
					}
					key := contract.Digest([]string{id.Name, string(data[fset.PositionFor(d.Pos(), false).Offset:fset.PositionFor(d.End(), false).Offset])})
					sides[key] += side
					decls = append(decls, decl{contract.Ref{Path: file, Line: fset.PositionFor(id.Pos(), false).Line, Symbol: id.Name}, key})
				}
				switch v := d.(type) {
				case *ast.FuncDecl:
					record(v.Name)
				case *ast.GenDecl:
					for _, spec := range v.Specs {
						switch s := spec.(type) {
						case *ast.TypeSpec:
							record(s.Name)
						case *ast.ValueSpec:
							for _, n := range s.Names {
								record(n)
							}
						}
					}
				}
			}
		}
		for _, item := range decls {
			if strings.Contains(sides[item.key], "head") && strings.Contains(sides[item.key], "base") {
				continue
			}
			ref := item.ref
			names[ref.Symbol] = true
			c.Declarations = append(c.Declarations, fmt.Sprintf("%s:%d %s", ref.Path, ref.Line, ref.Symbol))
			if files[rel] && c.Required[len(c.Required)-1] == ref.Path {
				if _, ok := c.Anchors[ref.Path]; !ok {
					c.Anchors[ref.Path] = ref
				}
			}
		}
	}
	if len(files) < len(changed) {
		c.Partial = true
		c.Required = append(c.Required, "artifacts/diff.patch")
	} else if len(changed) == 0 {
		c.Required = []string{"artifacts/plan.md"}
	}
	if len(names) == 0 {
		return c, nil
	}
	idx := newIndex(read("head/go.mod"))
	count := 0
	err = fs.WalkDir(dir.FS(), "head", func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "vendor" || d.Name() == "node_modules" || strings.HasPrefix(d.Name(), ".")) {
			return fs.SkipDir
		}
		if !strings.HasSuffix(file, ".go") || !d.Type().IsRegular() {
			return nil
		}
		count++
		if count > 3000 {
			c.Partial = true
			return fs.SkipAll
		}
		src := read(file)
		set := idx.set
		f, err := parser.ParseFile(set, file, src, parser.SkipObjectResolution)
		if err != nil {
			c.Partial = true
			return nil
		}
		idx.add(file, f, len(src))
		ast.Inspect(f, func(n ast.Node) bool {
			ref := func(id *ast.Ident) string {
				return fmt.Sprintf("%s:%d %s", file, set.PositionFor(id.Pos(), false).Line, id.Name)
			}
			switch v := n.(type) {
			case *ast.CallExpr:
				id, _ := v.Fun.(*ast.Ident)
				if sel, ok := v.Fun.(*ast.SelectorExpr); ok {
					id = sel.Sel
				}
				if id != nil && names[id.Name] {
					if strings.HasSuffix(file, "_test.go") {
						c.Tests = append(c.Tests, ref(id))
					} else {
						c.Callers = append(c.Callers, ref(id))
					}
				}
			case *ast.InterfaceType:
				for _, m := range v.Methods.List {
					for _, id := range m.Names {
						if names[id.Name] {
							c.Interfaces = append(c.Interfaces, ref(id))
						}
					}
				}
			}
			return true
		})
		return nil
	})
	idx.describe(&c)
	sort.Strings(c.Required)
	return c, err
}
