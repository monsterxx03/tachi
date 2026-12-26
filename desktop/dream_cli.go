package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/monsterxx03/tachi/agent/memory"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/dream"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/httpx"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/session"
)

// runDreamCLI handles `tachi-headless dream status` and `tachi-headless dream migrate [--force]`.
// Runs before the host lock so operators can inspect status or trigger one-time legacy cleanup
// migration while the headless service is running.
func runDreamCLI(args []string) int {
	sub := "status"
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}
	switch sub {
	case "status":
		cwd, _ := os.Getwd()
		type dom struct {
			name string
			root string
		}
		domains := []dom{{"全局", filepath.Join(config.BaseDir(), "memory")}}
		if p := memory.ProjectMemoryDir(cwd); p != "" {
			domains = append(domains, dom{"项目", p})
		}
		for _, d := range domains {
			st := dream.LoadState(d.root)
			prof, _ := memory.ReadProfile(d.root)
			arch, _ := memory.ReadArchive(d.root)
			last := "从未整理"
			if !st.LastDreamAt.IsZero() {
				last = st.LastDreamAt.Format("2006-01-02 15:04")
			}
			extra := ""
			if memory.NeedsMigration(d.root) {
				extra = " [有待迁移的旧记忆]"
			} else if st.Migrated {
				extra = " [已迁移]"
			}
			fmt.Printf("- %s（%s）：上次整理 %s；常驻名片 %d 条；精简档案 %d 条%s\n",
				d.name, d.root, last, len(prof), len(arch.Records), extra)
		}
		return 0

	case "migrate":
		force := false
		for _, a := range args[1:] {
			if a == "--force" || a == "-f" || a == "force" {
				force = true
			}
		}
		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "load config: %v\n", err)
			return 1
		}
		httpx.ApplySystemProxy(cfg.IgnoreSystemProxy)
		name := cfg.DefaultProviderName()
		if name == "" {
			fmt.Fprintln(os.Stderr, "no default provider configured")
			return 1
		}
		resolved, err := llm.BuildProvider(cfg, name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "resolve provider: %v\n", err)
			return 1
		}
		var sessions []*session.Session
		if sm, smErr := session.NewManager(nil); smErr == nil {
			sessions, _ = sm.List()
		}
		cwd, _ := os.Getwd()
		results, err := dream.MigrateAllDomains(context.Background(), sessions, []string{cwd}, force, dream.RunConfig{
			FallbackProvider: resolved.Provider,
			DreamProvider:    cfg.Dream.Provider,
			Config:           cfg,
			MaxTokens:        cfg.MaxTokens,
			Logger:           logger.Default(),
			OnProgress: func(msg string) {
				fmt.Println(msg)
			},
		})
		if len(results) == 0 && err == nil {
			fmt.Println("没有发现需要迁移的旧记忆。")
			return 0
		}
		for _, r := range results {
			fmt.Println(r.Summary())
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "migrate error: %v\n", err)
			return 1
		}
		return 0

	default:
		fmt.Fprintln(os.Stderr, "usage: tachi-headless dream [status | migrate [--force]]")
		return 2
	}
}
