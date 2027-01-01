package review

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Use the same Go evidence before implementation and during review.
func (s *Signals) inspectGo(f *ast.File, file string) {
	for _, imp := range f.Imports {
		if name, err := strconv.Unquote(imp.Path.Value); err == nil {
			s.Imports = append(s.Imports, name)
		}
	}
	if strings.HasSuffix(file, "_test.go") {
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Fuzz") && fn.Type.Params.NumFields() == 1 && fn.Type.Results.NumFields() == 0 {
				s.Fuzz = true
				break
			}
		}
	}
	if !s.Concurrent {
		ast.Inspect(f, func(node ast.Node) bool {
			switch node.(type) {
			case *ast.GoStmt, *ast.ChanType, *ast.SendStmt, *ast.SelectStmt:
				s.Concurrent = true
			}
			return !s.Concurrent
		})
	}
}

var fileHint = regexp.MustCompile(`(?:^|[[:space:]("'\x60\[])((?:[\pL\pN_./@+-]+\.(?:go|sql|proto|yaml|yml|toml|json|mod|sum|work|env)|\.env(?:\.example)?))\b`)

// Preflight inspects only explicit repository-relative hints and an existing
// candidate diff. Never traverse a module cache or load the project.
func Preflight(root, hints string, changed []string) (Signals, error) {
	var s Signals
	dir, err := os.OpenRoot(root)
	if err != nil {
		return s, err
	}
	defer dir.Close()
	if st, err := dir.Lstat("go.mod"); err == nil {
		s.GoModule = st.Mode().IsRegular()
	}
	seen := map[string]bool{}
	inspect := func(file string) {
		file = strings.TrimPrefix(file, "./")
		if !fs.ValidPath(file) || file == "." || seen[file] || len(seen) >= 32 || strings.HasPrefix(file, ".git/") || strings.Contains(file, "/.git/") {
			return
		}
		st, err := dir.Lstat(file)
		if err != nil || !st.Mode().IsRegular() {
			return
		}
		seen[file] = true
		s.Paths = append(s.Paths, file)
		if !strings.HasSuffix(file, ".go") || st.Size() > 1<<20 {
			return
		}
		data, err := dir.ReadFile(file)
		if err != nil {
			return
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, data, parser.SkipObjectResolution)
		if err == nil {
			s.inspectGo(f, file)
		}
	}
	for _, file := range changed {
		inspect(file)
	}
	for _, m := range fileHint.FindAllStringSubmatch(hints, 128) {
		path := m[1]
		inspect(path)
		if !seen[path] && (strings.HasPrefix(path, "head/") || strings.HasPrefix(path, "base/")) {
			inspect(path[5:])
		}
	}
	return s, nil
}
