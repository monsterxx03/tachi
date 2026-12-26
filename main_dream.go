package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/monsterxx03/tachi/agent/memory"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/dream"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/httpx"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/session"
	"github.com/urfave/cli/v3"
)

func runDreamStatus(_ context.Context, _ *cli.Command) error {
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
	return nil
}

func runDreamMigrate(ctx context.Context, cmd *cli.Command) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	httpx.ApplySystemProxy(cfg.IgnoreSystemProxy)
	name := cfg.DefaultProviderName()
	if name == "" {
		return fmt.Errorf("no default provider configured")
	}
	resolved, err := llm.BuildProvider(cfg, name)
	if err != nil {
		return fmt.Errorf("resolve provider: %w", err)
	}

	var sessions []*session.Session
	if sm, smErr := session.NewManager(nil); smErr == nil {
		sessions, _ = sm.List()
	}
	cwd, _ := os.Getwd()
	force := cmd.Bool("force")

	results, err := dream.MigrateAllDomains(ctx, sessions, []string{cwd}, force, dream.RunConfig{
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
		return nil
	}
	for _, r := range results {
		fmt.Println(r.Summary())
	}
	return err
}
