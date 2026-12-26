// Package jevmatch defines the Jev question contract for memory relevance
// scoring. Keeping the question builder in its own package mirrors
// agent/mcp/jevsearch: eval case sweeps and production scoring share the exact
// same question text so calibrated thresholds stay coupled to what production
// actually sends.
package jevmatch

import (
	"fmt"
	"strings"

	"github.com/monsterxx03/tachi/pkg/jev"
)

// Candidate is the minimal, fixed-shape description of one archive entry judged
// by Jev against a user query.
type Candidate struct {
	ID       string
	Domain   string // "global" or "project"
	Title    string
	Triggers []string
}

// Initial thresholds before local calibration on a user's migrated archive.
// Run `JEV_API_KEY=... JEV_MEMORY_EVAL_FILE=... go test ./agent/memory/jevmatch/ -run TestJevMemoryEval -v`
// against real migrated memories to sweep deployment-specific cutoffs.
const (
	DefaultAutoThreshold   = 0.60
	DefaultSearchThreshold = 0.35

	Yes = "This memory provides a directly relevant past decision, constraint, pitfall, or user/project fact needed for this request."
	No  = "This memory is about an unrelated topic or only shares a superficial word without helping this request."
)

// Instructions returns the fixed-shape question text for one candidate.
func Instructions(c Candidate) string {
	return fmt.Sprintf("Memory %s (domain: %s; keywords: %s): %s\nIs this stored memory directly relevant to answering or handling the user's request?",
		c.ID, c.Domain, strings.Join(c.Triggers, ", "), strings.TrimSpace(c.Title))
}

// Question constructs a noul question asking whether this archive entry is
// directly useful for answering the request carried in state.
func Question(c Candidate) jev.Question {
	return jev.NewNoul(Instructions(c), jev.NoulCriteria{Yes: Yes, No: No})
}
