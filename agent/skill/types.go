// Package skill provides the Skill mechanism for Tachi - reusable capability
// modules that inject domain-specific instructions into agent conversations.
package skill

import (
	"fmt"
	"strings"
)

// SkillMeta is the lightweight metadata returned by List().
// Used for LLM routing and /skill list display.
type SkillMeta struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	Source      string   `json:"source"`  // "project" | "claude" | "cursor" | "global" | "omarchy" | "builtin"
	Enabled     bool     `json:"enabled"` // false (enabled: false in frontmatter) → not loaded/activatable
}

// Skill is the full parsed skill, returned by Load().
type Skill struct {
	Meta       SkillMeta         `json:"meta"`
	Body       string            `json:"body"`        // SKILL.md body (minus frontmatter)
	RawContent string            `json:"raw_content"` // complete SKILL.md text
	Dir        string            `json:"dir"`         // absolute path to skill directory; empty for built-in skills
	Files      map[string]string `json:"files"`       // supporting files, relative path → content
}

const (
	SourceProject = "project"
	SourceClaude  = "claude"
	SourceCursor  = "cursor"
	SourceGlobal  = "global"
	// SourceOmarchy is the skills omarchy ships FOR agents on an omarchy machine
	// (see omarchy.go). Read-only like claude/cursor: the directory belongs to the
	// package manager, so a skill created or deleted there would not survive an
	// update.
	SourceOmarchy = "omarchy"
	// SourceBuiltin is the skills embedded in the Tachi binary itself
	// (see builtin.go). Read-only: there is no directory on this machine.
	SourceBuiltin = "builtin"
)

// isWritableSource checks whether a source string is valid for write
// operations (Create/Update/Delete). Only "project" (.tachi/skills/) and
// "global" (~/.tachi/skills/) are writable; claude/cursor/omarchy/builtin are
// read-only (imported for compatibility, shipped with the OS, or embedded in
// the binary).
func isWritableSource(s string) bool {
	return s == SourceProject || s == SourceGlobal
}

// ValidateName checks whether a skill name is valid:
// non-empty, ≤64 characters, single path component (no separators, "..", or control chars).
func ValidateName(name string) error {
	if len(name) == 0 {
		return fmt.Errorf("skill name must not be empty")
	}
	if len(name) > 64 {
		return fmt.Errorf("skill name %q exceeds 64 characters", name)
	}
	if name == "." || name == ".." || strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("skill name %q contains illegal path characters", name)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("skill name %q contains control characters", name)
		}
	}
	return nil
}

// MaxDescriptionLen is the maximum length for a skill description.
const MaxDescriptionLen = 1024
