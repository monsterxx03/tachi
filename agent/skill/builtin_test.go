package skill

import (
	"os"
	"strings"
	"testing"
)

// storeWithBuiltin builds an isolated store (no machine dirs) carrying the embedded skills.
func storeWithBuiltin(dirs, sources []string) *Store {
	s := newStore(dirs, sources)
	s.builtin = builtinSkillsFS()
	return s
}

// Every install ships the built-in skills with no setup: they are in the binary, not on disk.
func TestBuiltinSkillsAreListedAndLoadable(t *testing.T) {
	s := storeWithBuiltin(nil, nil)

	metas := s.List()
	var found *SkillMeta
	for i := range metas {
		if metas[i].Name == "tachi-config" {
			found = &metas[i]
		}
	}
	if found == nil {
		t.Fatalf("List() = %+v, want the built-in tachi-config skill", metas)
	}
	if found.Source != SourceBuiltin {
		t.Errorf("source = %q, want %q", found.Source, SourceBuiltin)
	}
	if found.Description == "" || !found.Enabled {
		t.Errorf("built-in meta = %+v, want an enabled skill with a description", *found)
	}

	sk, err := s.Load("tachi-config")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if sk.Meta.Source != SourceBuiltin {
		t.Errorf("loaded source = %q, want %q", sk.Meta.Source, SourceBuiltin)
	}
	if sk.Dir != "" {
		t.Errorf("Dir = %q, want empty for an embedded skill", sk.Dir)
	}
	if !strings.Contains(sk.Body, "provider") {
		t.Errorf("body does not mention provider config: %q", sk.Body[:min(len(sk.Body), 80)])
	}
}

// The user's own version wins, wherever it lives — the built-in layer is scanned last.
func TestUserSkillShadowsBuiltin(t *testing.T) {
	projectDir := t.TempDir()
	writeSkill(t, projectDir, "tachi-config", "My own config skill")
	s := storeWithBuiltin([]string{projectDir}, []string{SourceProject})

	metas := s.List()
	var count int
	for _, m := range metas {
		if m.Name == "tachi-config" {
			count++
			if m.Source != SourceProject || m.Description != "My own config skill" {
				t.Errorf("tachi-config resolved to %+v, want the project copy", m)
			}
		}
	}
	if count != 1 {
		t.Errorf("tachi-config listed %d times, want 1", count)
	}

	sk, err := s.Load("tachi-config")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if sk.Meta.Source != SourceProject {
		t.Errorf("loaded source = %q, want %q", sk.Meta.Source, SourceProject)
	}
}

// A built-in skill is read-only: deleting or updating it must name the read-only source
// instead of saying the skill does not exist.
func TestBuiltinSkillCannotBeModified(t *testing.T) {
	s := storeWithBuiltin(nil, nil)

	if err := s.Delete("tachi-config", ""); err == nil {
		t.Error("Delete of a built-in skill succeeded, want an error")
	} else if !strings.Contains(err.Error(), SourceBuiltin) {
		t.Errorf("Delete error = %v, want it to name the %q source", err, SourceBuiltin)
	}

	if _, err := s.Update("tachi-config", "new desc", "", nil, ""); err == nil {
		t.Error("Update of a built-in skill succeeded, want an error")
	} else if !strings.Contains(err.Error(), SourceBuiltin) {
		t.Errorf("Update error = %v, want it to name the %q source", err, SourceBuiltin)
	}
}

// The embedded tree always carries a SKILL.md with valid frontmatter for every shipped skill:
// a broken file would only surface at runtime as a mystery missing skill.
func TestBuiltinSkillFilesAreValid(t *testing.T) {
	entries, err := os.ReadDir("builtin")
	if err != nil {
		t.Fatalf("read builtin dir: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("no built-in skills in agent/skill/builtin")
	}
	for _, e := range entries {
		if !e.IsDir() {
			t.Errorf("builtin/%s is not a skill directory", e.Name())
			continue
		}
		data, err := os.ReadFile("builtin/" + e.Name() + "/SKILL.md")
		if err != nil {
			t.Errorf("builtin/%s: %v", e.Name(), err)
			continue
		}
		fm, body, err := parseFrontmatter(string(data))
		if err != nil {
			t.Errorf("builtin/%s: %v", e.Name(), err)
			continue
		}
		if fm.Name != e.Name() {
			t.Errorf("builtin/%s: frontmatter name = %q, want the directory name", e.Name(), fm.Name)
		}
		if fm.Description == "" {
			t.Errorf("builtin/%s: empty description", e.Name())
		}
		if strings.TrimSpace(body) == "" {
			t.Errorf("builtin/%s: empty body", e.Name())
		}
	}
}
