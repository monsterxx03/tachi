package jevmatch

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/pkg/jev"
)

// TestJevMemoryEval is an opt-in offline-safe calibration harness for sweeping
// memory.jev_threshold against a real migrated archive.
//
// Usage:
//
//	JEV_API_KEY=... JEV_MEMORY_EVAL_FILE=/path/to/cases.json \
//	  go test ./agent/memory/jevmatch/ -run TestJevMemoryEval -v
func TestJevMemoryEval(t *testing.T) {
	apiKey := os.Getenv("JEV_API_KEY")
	evalFile := os.Getenv("JEV_MEMORY_EVAL_FILE")
	if apiKey == "" || evalFile == "" {
		t.Skip("set JEV_API_KEY and JEV_MEMORY_EVAL_FILE to sweep memory Jev thresholds")
	}

	raw, err := os.ReadFile(evalFile)
	if err != nil {
		t.Fatalf("read eval file: %v", err)
	}
	var cases []struct {
		Query      string      `json:"query"`
		Candidates []Candidate `json:"candidates"`
		Expected   []string    `json:"expected"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("parse eval file: %v", err)
	}

	opts := []jev.Option{}
	if base := os.Getenv("JEV_BASE_URL"); base != "" {
		opts = append(opts, jev.WithBaseURL(base))
	}
	if model := os.Getenv("JEV_EVAL_MODEL"); model != "" {
		opts = append(opts, jev.WithModel(model))
	}
	client, err := jev.NewClient(apiKey, opts...)
	if err != nil {
		t.Fatalf("jev client: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	for i, tc := range cases {
		qs := make(map[string]jev.Question, len(tc.Candidates))
		for _, c := range tc.Candidates {
			qs[c.ID] = Question(c)
		}
		resp, err := client.Evaluate(ctx, tc.Query, qs)
		if err != nil {
			t.Fatalf("case %d (%q): %v", i, tc.Query, err)
		}
		t.Logf("case %d query=%q expected=%v", i, tc.Query, tc.Expected)
		for _, c := range tc.Candidates {
			if a, ok := resp.Answers[c.ID]; ok && a.Noul != nil {
				t.Logf("  %s (%s): %.3f", c.ID, c.Title, *a.Noul)
			} else {
				t.Logf("  %s (%s): -", c.ID, c.Title)
			}
		}
	}
}
