package skill

import (
	"embed"
	"io/fs"
)

// The skills Tachi ships inside its own binary.
//
// Unlike omarchy's tree (omarchy.go), which is scanned off the machine, these live in the
// repository under agent/skill/builtin/<name>/SKILL.md and are embedded at build time: every
// install has them with no setup, on every OS, and they cannot drift from the binary that reads
// them. They are the LAST root scanned (after omarchy), so a copy of the same name in the
// project, ~/.tachi/skills or omarchy's tree wins — the user's own version is the more specific
// statement of what they want. Read-only: there is no per-machine directory to write back to.
//
//go:embed all:builtin
var builtinFiles embed.FS

// builtinSkillsFS returns the root holding one subdirectory per shipped skill, or nil when the
// embedded tree cannot be opened (not possible for a valid embed path).
func builtinSkillsFS() fs.FS {
	sub, err := fs.Sub(builtinFiles, "builtin")
	if err != nil {
		return nil
	}
	return sub
}
