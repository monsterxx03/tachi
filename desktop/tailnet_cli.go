package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/tailnet"
)

// runTailnetStatusCLI implements `tachi-headless tailnet [--json]`.
//
// It is called BEFORE the host lock is taken, and that order is the point: it is a
// read-only status view of the machine's embedded tailnet node, and when a host is
// running it asks that host (through the published LocalAPI credential). Taking the
// lock first would make the normal case — the service is up, show me what it sees —
// refuse to start.
func runTailnetStatusCLI(args []string) int {
	asJSON := false
	for _, a := range args {
		switch a {
		case "--json", "-json":
			asJSON = true
		case "-h", "--help":
			fmt.Fprintln(os.Stdout, "usage: tachi-headless tailnet [--json]")
			return 0
		default:
			fmt.Fprintf(os.Stderr, "unknown argument %q\nusage: tachi-headless tailnet [--json]\n", a)
			return 2
		}
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		return 1
	}
	rep := tailnet.ReadReport(context.Background(), cfg)
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintf(os.Stderr, "encode: %v\n", err)
			return 1
		}
		return 0
	}
	rep.WriteText(os.Stdout)
	return 0
}
