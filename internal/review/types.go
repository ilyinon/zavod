package review

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
)

// An in-memory importer restricted to the snapshot. Never run project code,
// download dependencies or read a developer's local module cache.
type index struct {
	set      *token.FileSet
	mod      string
	files    map[string][]*ast.File
	loaded   map[string]*types.Package
	checking map[string]bool
	info     types.Info
	size     int
	limited  bool
}

func newIndex(mod []byte) *index {
	x := &index{set: token.NewFileSet(), files: map[string][]*ast.File{}, loaded: map[string]*types.Package{}, checking: map[string]bool{}, info: types.Info{Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}}}
	for line := range strings.SplitSeq(string(mod), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "module" {
			x.mod = strings.Trim(fields[1], "\"")
			break
		}
	}
	return x
}
func (x *index) add(file string, f *ast.File, size int) {
	if x.mod == "" {
		return
	}
	x.size += size
	pkg := path.Join(x.mod, path.Dir(strings.TrimPrefix(file, "head/")))
	if strings.HasSuffix(file, "_test.go") && strings.HasSuffix(f.Name.Name, "_test") {
		pkg += "_test"
	}
	if x.size > 12<<20 || len(x.files) >= 256 && x.files[pkg] == nil {
		x.limited = true
		return
	}
	x.files[pkg] = append(x.files[pkg], f)
}
func (x *index) Import(name string) (*types.Package, error) {
	if pkg := x.loaded[name]; pkg != nil {
		return pkg, nil
	}
	if x.checking[name] || len(x.files[name]) == 0 {
		return nil, fmt.Errorf("unresolved %s", name)
	}
	x.checking[name] = true
	config := types.Config{Importer: x, Error: func(error) { x.limited = true }, DisableUnusedImportCheck: true}
	pkg, err := config.Check(name, x.set, x.files[name], &x.info)
	delete(x.checking, name)
	if pkg != nil {
		x.loaded[name] = pkg
		return pkg, nil
	}
	return nil, err
}
func (x *index) describe(c *Context) {
	if x.mod == "" {
		return
	}
	changed := map[string]bool{}
	affected := map[string]bool{}
	for _, file := range c.Signals.Paths {
		if strings.HasSuffix(file, ".go") {
			affected[path.Join(x.mod, path.Dir(file))] = true
		}
	}
	for _, decl := range c.Declarations {
		changed[decl] = true
	}
	reverse := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(x.files)) {
		for _, f := range x.files[name] {
			for _, imp := range f.Imports {
				dep, err := strconv.Unquote(imp.Path.Value)
				if err == nil {
					reverse[dep] = append(reverse[dep], name)
				}
			}
		}
	}
	queue := slices.Sorted(maps.Keys(affected))
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		for _, user := range reverse[key] {
			if !affected[user] {
				affected[user] = true
				queue = append(queue, user)
				c.Dependents = append(c.Dependents, user)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(affected)) {
		_, _ = x.Import(name)
	}
	ref := func(p token.Pos, name string) string {
		v := x.set.PositionFor(p, false)
		return fmt.Sprintf("%s:%d %s", v.Filename, v.Line, name)
	}
	relevant := map[types.Object]bool{}
	var interfaces, concrete []*types.Named
	for id, obj := range x.info.Defs {
		if obj == nil {
			continue
		}
		if changed[ref(id.Pos(), id.Name)] {
			relevant[obj] = true
		}
		if t, ok := obj.(*types.TypeName); ok {
			if typ, ok := t.Type().(*types.Named); ok && typ.TypeParams().Len() == 0 {
				if iface, ok := typ.Underlying().(*types.Interface); ok {
					if iface.NumMethods() > 0 && iface.IsMethodSet() {
						interfaces = append(interfaces, typ)
					}
				} else {
					concrete = append(concrete, typ)
				}
			}
		}
	}
	mismatch := map[string]bool{}
	for id, obj := range x.info.Uses {
		if _, ok := obj.(*types.Func); !ok {
			continue
		}
		key := ref(id.Pos(), id.Name)
		if relevant[obj] {
			c.Resolved = append(c.Resolved, key+" → "+obj.Pkg().Path()+"."+obj.Name())
		} else if obj.Pkg() != nil {
			mismatch[key] = true
		}
	}
	if !x.limited {
		c.Callers = slices.DeleteFunc(c.Callers, func(v string) bool { return mismatch[v] })
		c.Tests = slices.DeleteFunc(c.Tests, func(v string) bool { return mismatch[v] })
	}
	if len(interfaces)*len(concrete) <= 50000 {
		for _, it := range interfaces {
			for _, typ := range concrete {
				if !relevant[it.Obj()] && !relevant[typ.Obj()] {
					match := false
					for method := range typ.Methods() {
						if relevant[method] {
							match = true
							break
						}
					}
					if !match {
						continue
					}
				}
				if types.Implements(types.NewPointer(typ), it.Underlying().(*types.Interface)) {
					c.Implementations = append(c.Implementations, typ.String()+" implements "+it.String())
				}
			}
		}
	} else {
		x.limited = true
	}
	slices.Sort(c.Resolved)
	slices.Sort(c.Implementations)
	slices.Sort(c.Dependents)
	c.TypePartial = x.limited
}
