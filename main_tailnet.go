package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/tailnet"
)

// runTailnetStatus implements `tachi tailnet`: a read-only view of this machine's
// embedded tailnet node. It only reads what the hosting process published and (when it
// is running) asks its loopback LocalAPI for the peer list; it never takes the lock
// and never starts a node.
func runTailnetStatus(ctx context.Context, cmd *cli.Command) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	rep := tailnet.ReadReport(ctx, cfg)
	if cmd.Bool("json") {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	rep.WriteText(os.Stdout)
	return nil
}
