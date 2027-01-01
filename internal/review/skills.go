package review

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"reviewloop/internal/contract"
)

//go:embed skills/*/SKILL.md
var builtins embed.FS

type Registry map[string]string

// Load reads only known names from the operator's trusted override directory.
// The controller freezes the complete registry in the input manifest.
func Load(dir string) (Registry, error) {
	return LoadTopics(dir, nil)
}

var topicName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)

// LoadTopics accepts only explicitly configured files under the trusted root.
// Custom topics cannot override built-in routes or create agent roles.
func LoadTopics(dir string, topics map[string]contract.SkillTopic) (Registry, error) {
	if len(topics) > 32 || len(topics) > 0 && dir == "" {
		return nil, fmt.Errorf("skill_topics requires skills_dir and supports up to 32 topics")
	}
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
	for name, topic := range topics {
		if !topicName.MatchString(name) || len(topic.Roles) == 0 || len(topic.Keywords) == 0 || len(topic.Keywords) > 16 {
			return nil, fmt.Errorf("invalid skill topic %q", name)
		}
		for _, role := range topic.Roles {
			if role != "test_generator" && !slices.Contains(contract.Roles, role) {
				return nil, fmt.Errorf("unknown role %q for %s", role, name)
			}
		}
		for _, term := range topic.Keywords {
			if len(term) > 80 || strings.TrimSpace(terms(term)) == "" {
				return nil, fmt.Errorf("invalid keyword for %s", name)
			}
		}
		file := "skills/" + name + "/SKILL.md"
		if slices.Contains(names, file) {
			return nil, fmt.Errorf("reserved skill topic %q", name)
		}
		names = append(names, file)
	}
	for _, name := range names {
		var data []byte
		id := strings.Split(name, "/")[1]
		_, custom := topics[id]
		if !custom {
			data, err = builtins.ReadFile(name)
			if err != nil {
				return nil, err
			}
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
			} else if custom || !os.IsNotExist(e) {
				return nil, e
			}
		}
		if len(data) > 32768 || !utf8.Valid(data) || strings.TrimSpace(string(data)) == "" {
			return nil, fmt.Errorf("invalid skill %s", name)
		}
		out[id] = string(data)
	}
	return out, nil
}
