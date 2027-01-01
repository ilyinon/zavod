package review

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

//go:embed skills/*/SKILL.md
var builtins embed.FS

type Registry map[string]string

// Load reads only known names from the operator's trusted override directory.
// The controller freezes the complete registry in the input manifest.
func Load(dir string) (Registry, error) {
	var root *os.Root
	if dir != "" {
		if !filepath.IsAbs(dir) {
			return nil, fmt.Errorf("skills_dir должен быть абсолютным")
		}
		var err error
		root, err = os.OpenRoot(dir)
		if err != nil {
			return nil, err
		}
		defer root.Close()
	}
	names, err := fs.Glob(builtins, "skills/*/SKILL.md")
	if err != nil {
		return nil, err
	}
	out := Registry{}
	for _, name := range names {
		data, err := builtins.ReadFile(name)
		if err != nil {
			return nil, err
		}
		if root != nil {
			rel := strings.TrimPrefix(name, "skills/")
			info, e := root.Stat(rel)
			if e == nil {
				if !info.Mode().IsRegular() || info.Size() > 32768 {
					return nil, fmt.Errorf("invalid skill %s", rel)
				}
				data, err = root.ReadFile(rel)
				if err != nil {
					return nil, err
				}
			} else if !os.IsNotExist(e) {
				return nil, e
			}
		}
		if len(data) > 32768 || !utf8.Valid(data) || strings.TrimSpace(string(data)) == "" {
			return nil, fmt.Errorf("invalid skill %s", name)
		}
		out[strings.Split(name, "/")[1]] = string(data)
	}
	return out, nil
}

func (r Registry) Prompt(role, signals string) string {
	names := []string{role}
	if role == "planner" || role == "review_consistency" || role == "review_minimalism" {
		names = append(names, "architecture")
	}
	if role == "author" || role == "review_correctness" || role == "test_generator" {
		names = append(names, "testing")
	}
	lower := strings.ToLower(signals)
	for name, patterns := range map[string][]string{
		"go": {".go", "go.mod", "golang"}, "temporal": {"temporal", "workflow."}, "postgresql": {"pgx", "postgres", ".sql", "lib/pq"},
		"grpc": {"grpc", ".proto"}, "kubernetes": {"k8s", "kubernetes", "helm", "deployment.yaml"}, "gitlab_ci": {"gitlab-ci", "gitlab ci"},
	} {
		for _, v := range patterns {
			if strings.Contains(lower, v) {
				names = append(names, name)
				break
			}
		}
	}
	sort.Strings(names[1:])
	var b strings.Builder
	for _, name := range names {
		b.WriteString(r[name])
		b.WriteString("\n")
	}
	return b.String()
}
