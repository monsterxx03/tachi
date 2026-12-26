package dream

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/agent/memory"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/session"
)

const (
	defaultMigrateChunkChars       = 25_000
	defaultMigrateMaxFilesPerChunk = 5
)

// MigrateOptions configures a single-domain legacy cleanup migration.
type MigrateOptions struct {
	Domain          string // "global" or "project"
	Root            string // git root for project domain
	MemoryRoot      string // target domain memory directory
	GlobalDir       string // global memory directory (defaults to ~/.tachi/memory)
	ForceFromBackup bool   // re-migrate from legacy/ backup directory
	ChunkCharBudget int    // max legacy characters per LLM chunk
	RunConfig       RunConfig
}

// MigrateResult summarizes what a migration pass produced.
type MigrateResult struct {
	Domain         string
	MemoryRoot     string
	LegacyFiles    int
	GlobalProfile  int
	GlobalArchive  int
	ProjectProfile int
	ProjectArchive int
	BackupDir      string
	Skipped        bool
}

// Summary formats a concise human-readable report for CLI or /dream migrate.
func (r *MigrateResult) Summary() string {
	if r == nil {
		return ""
	}
	if r.Skipped {
		return fmt.Sprintf("%s（%s）：无需迁移", r.Domain, r.MemoryRoot)
	}
	if r.Domain == memory.DomainProject {
		return fmt.Sprintf("项目（%s）：清洗 %d 个旧文件 → 项目名片 %d 条 / 项目档案 %d 条（并归位至全局：名片 %d / 档案 %d），旧文件已备份至 %s",
			r.MemoryRoot, r.LegacyFiles, r.ProjectProfile, r.ProjectArchive, r.GlobalProfile, r.GlobalArchive, r.BackupDir)
	}
	return fmt.Sprintf("全局（%s）：清洗 %d 个旧文件 → 个人名片 %d 条 / 个人档案 %d 条，旧文件已备份至 %s",
		r.MemoryRoot, r.LegacyFiles, r.GlobalProfile, r.GlobalArchive, r.BackupDir)
}

// MigrateDomain acquires the domain dream lock and performs a one-time deep
// cleaning migration from legacy topics/inbox files into profile.md + memories.json,
// moving the original files into legacy/ on success.
func MigrateDomain(ctx context.Context, opts MigrateOptions) (*MigrateResult, error) {
	if opts.MemoryRoot == "" {
		return nil, fmt.Errorf("migrate: empty memory root")
	}
	if !opts.ForceFromBackup && !memory.NeedsMigration(opts.MemoryRoot) {
		return &MigrateResult{Domain: opts.Domain, MemoryRoot: opts.MemoryRoot, Skipped: true}, nil
	}
	if !AcquireLock(opts.MemoryRoot) {
		return nil, fmt.Errorf("migrate: lock held for %s", opts.MemoryRoot)
	}
	defer ReleaseLock(opts.MemoryRoot)

	provider, err := resolveAndWrapProvider(opts.RunConfig)
	if err != nil {
		return nil, err
	}
	return migrateDomainUnlocked(ctx, opts, provider)
}

func migrateDomainUnlocked(ctx context.Context, opts MigrateOptions, provider llm.Provider) (*MigrateResult, error) {
	l := opts.RunConfig.Logger
	if l == nil {
		l = logger.Default()
	}
	globalDir := opts.GlobalDir
	if globalDir == "" {
		globalDir = filepath.Join(config.BaseDir(), "memory")
	}
	_ = EnsureMemoryDir(globalDir)
	_ = EnsureMemoryDir(opts.MemoryRoot)

	docs, err := memory.ReadLegacyDocs(opts.MemoryRoot, opts.ForceFromBackup)
	if err != nil {
		return nil, fmt.Errorf("migrate: read legacy docs: %w", err)
	}
	if opts.ForceFromBackup && len(docs) == 0 {
		return &MigrateResult{Domain: opts.Domain, MemoryRoot: opts.MemoryRoot, Skipped: true}, nil
	}

	res := &MigrateResult{
		Domain:      opts.Domain,
		MemoryRoot:  opts.MemoryRoot,
		LegacyFiles: len(docs),
	}

	if len(docs) > 0 {
		chunkBudget := opts.ChunkCharBudget
		if chunkBudget <= 0 {
			chunkBudget = defaultMigrateChunkChars
		}
		chunks := splitLegacyDocs(docs, chunkBudget, defaultMigrateMaxFilesPerChunk)
		maxTokens := dreamMaxOutputTokens(opts.RunConfig.MaxTokens)

		for i, chunk := range chunks {
			if err := migrateChunkWithSplit(ctx, opts, globalDir, provider, chunk, i+1, len(chunks), maxTokens); err != nil {
				return nil, err
			}
		}
	}

	// Count resulting items for summary.
	if gp, err := memory.ReadProfile(globalDir); err == nil {
		res.GlobalProfile = len(gp)
	}
	if ga, err := memory.ReadArchive(globalDir); err == nil {
		res.GlobalArchive = len(ga.Records)
	}
	if opts.Domain == memory.DomainProject {
		if pp, err := memory.ReadProfile(opts.MemoryRoot); err == nil {
			res.ProjectProfile = len(pp)
		}
		if pa, err := memory.ReadArchive(opts.MemoryRoot); err == nil {
			res.ProjectArchive = len(pa.Records)
		}
	}

	// Carry over legacy last_dream_at and session_watermarks BEFORE moving
	// last_dream.json into legacy/, so the first post-upgrade Dream does not
	// re-process months of already-consolidated historical sessions.
	legacyStatePath := filepath.Join(opts.MemoryRoot, memory.LegacyDreamStateFile)
	if opts.ForceFromBackup {
		legacyStatePath = filepath.Join(opts.MemoryRoot, memory.LegacyDir, memory.LegacyDreamStateFile)
	}
	legacyLastDream, legacyMarks := readLegacyWatermarks(legacyStatePath)

	if !opts.ForceFromBackup {
		backupDir, err := memory.MoveLegacyToBackup(opts.MemoryRoot)
		if err != nil {
			return nil, err
		}
		res.BackupDir = backupDir
	} else {
		res.BackupDir = filepath.Join(opts.MemoryRoot, memory.LegacyDir)
	}

	now := time.Now()
	if err := memory.UpdateState(ctx, opts.MemoryRoot, func(st *memory.DomainState) {
		st.Migrated = true
		st.MigratedAt = now
		st.MigrationSummary = res.Summary()
		if st.LastDreamAt.IsZero() && !legacyLastDream.IsZero() {
			st.LastDreamAt = legacyLastDream
		}
		if len(legacyMarks) > 0 {
			st.SessionWatermarks = mergeWatermarks(legacyMarks, st.SessionWatermarks)
		}
	}); err != nil {
		return nil, fmt.Errorf("migrate save state: %w", err)
	}

	l.Info(ctx, "legacy memory migration completed", "summary", res.Summary())
	return res, nil
}

// MigrateAllDomains discovers the global memory domain, every project memory
// domain referenced by sessions, plus extraDirs (e.g. current working dir),
// and migrates every domain that still has legacy files.
func MigrateAllDomains(ctx context.Context, sessions []*session.Session, extraDirs []string, forceFromBackup bool, cfg RunConfig) ([]*MigrateResult, error) {
	globalDir := filepath.Join(config.BaseDir(), "memory")

	type target struct {
		domain string
		root   string
		memDir string
	}
	seen := map[string]bool{}
	var targets []target
	add := func(domain, root, memDir string) {
		if memDir == "" || seen[memDir] {
			return
		}
		seen[memDir] = true
		targets = append(targets, target{domain: domain, root: root, memDir: memDir})
	}

	// Always check global first so personal preferences are ready before project migrations run.
	add(memory.DomainGlobal, "", globalDir)
	for _, s := range sessions {
		if root := FindGitRoot(s.WorkingDir); root != "" {
			add(memory.DomainProject, root, filepath.Join(root, ".tachi", "memory"))
		}
	}
	for _, dir := range extraDirs {
		if root := FindGitRoot(dir); root != "" {
			add(memory.DomainProject, root, filepath.Join(root, ".tachi", "memory"))
		}
	}

	var results []*MigrateResult
	var errs []string
	for _, tgt := range targets {
		if !forceFromBackup && !memory.NeedsMigration(tgt.memDir) {
			continue
		}
		res, err := MigrateDomain(ctx, MigrateOptions{
			Domain:          tgt.domain,
			Root:            tgt.root,
			MemoryRoot:      tgt.memDir,
			GlobalDir:       globalDir,
			ForceFromBackup: forceFromBackup,
			RunConfig:       cfg,
		})
		if err != nil {
			if cfg.OnProgress != nil {
				cfg.OnProgress(fmt.Sprintf("迁移失败 %s（%s）：%v", tgt.domain, tgt.memDir, err))
			}
			errs = append(errs, fmt.Sprintf("%s (%s): %v", tgt.domain, tgt.memDir, err))
			continue
		}
		if cfg.OnProgress != nil {
			cfg.OnProgress("完成：" + res.Summary())
		}
		results = append(results, res)
	}
	if len(errs) > 0 {
		return results, fmt.Errorf("migration errors: %s", strings.Join(errs, "; "))
	}
	return results, nil
}

func migrateChunkWithSplit(
	ctx context.Context,
	opts MigrateOptions,
	globalDir string,
	provider llm.Provider,
	chunk []memory.LegacyDoc,
	chunkIdx, chunkTotal int,
	maxTokens int,
) error {
	if opts.RunConfig.OnProgress != nil {
		opts.RunConfig.OnProgress(fmt.Sprintf("正在清洗 %s（%s）第 %d/%d 批（%d 个文件）...",
			opts.Domain, opts.MemoryRoot, chunkIdx, chunkTotal, len(chunk)))
	}
	gProfile, _ := memory.ReadProfile(globalDir)
	gArchive, _ := memory.ReadArchive(globalDir)
	var pProfile []string
	var pArchive *memory.ArchiveData
	if opts.Domain == memory.DomainProject {
		pProfile, _ = memory.ReadProfile(opts.MemoryRoot)
		pArchive, _ = memory.ReadArchive(opts.MemoryRoot)
	}

	sysPrompt, userPrompt := BuildMigratePrompts(
		opts.Domain, opts.Root, gProfile, gArchive, pProfile, pArchive,
		chunk, chunkIdx, chunkTotal,
	)
	callCtx := llm.WithUsageKind(ctx, llm.UsageKindDream)
	content, err := chatComplete(callCtx, provider, []llm.Message{
		{Role: "system", Content: sysPrompt},
		{Role: "user", Content: userPrompt},
	}, llm.ChatOptions{
		MaxTokens: maxTokens,
		Thinking:  new(false),
	})
	if err != nil {
		return fmt.Errorf("migrate chunk %d/%d llm call: %w", chunkIdx, chunkTotal, err)
	}

	out, err := ParseConsolidationOutput(content)
	if err != nil {
		// If output was truncated/invalid JSON, automatically split the chunk in
		// half and retry — by file count when len(chunk) > 1, or by "---" blocks
		// when a single large topic file overflowed the output window.
		if left, right, ok := splitChunkInHalf(chunk); ok {
			if opts.RunConfig.OnProgress != nil {
				opts.RunConfig.OnProgress(fmt.Sprintf("第 %d/%d 批输出过长被截断，自动拆小重跑...", chunkIdx, chunkTotal))
			}
			if err := migrateChunkWithSplit(ctx, opts, globalDir, provider, left, chunkIdx, chunkTotal, maxTokens); err != nil {
				return err
			}
			return migrateChunkWithSplit(ctx, opts, globalDir, provider, right, chunkIdx, chunkTotal, maxTokens)
		}
		return fmt.Errorf("migrate chunk %d/%d parse: %w", chunkIdx, chunkTotal, err)
	}
	tagOpsSource(out.GlobalOps, "migrate")
	tagOpsSource(out.ProjectOps, "migrate")

	if len(out.GlobalOps) > 0 {
		if _, err := memory.ApplyOps(ctx, globalDir, memory.IDPrefixGlobal, out.GlobalOps, time.Time{}); err != nil {
			return fmt.Errorf("migrate apply global ops: %w", err)
		}
	}
	if opts.Domain == memory.DomainProject && len(out.ProjectOps) > 0 {
		if _, err := memory.ApplyOps(ctx, opts.MemoryRoot, memory.IDPrefixProject, out.ProjectOps, time.Time{}); err != nil {
			return fmt.Errorf("migrate apply project ops: %w", err)
		}
	}
	return nil
}

func splitChunkInHalf(chunk []memory.LegacyDoc) (left, right []memory.LegacyDoc, ok bool) {
	if len(chunk) > 1 {
		mid := len(chunk) / 2
		return chunk[:mid], chunk[mid:], true
	}
	if len(chunk) == 1 {
		blocks := memory.SplitByHR(chunk[0].Content)
		if len(blocks) > 1 {
			mid := len(blocks) / 2
			return []memory.LegacyDoc{{Name: chunk[0].Name + " (part 1)", Content: strings.Join(blocks[:mid], "\n\n---\n\n")}},
				[]memory.LegacyDoc{{Name: chunk[0].Name + " (part 2)", Content: strings.Join(blocks[mid:], "\n\n---\n\n")}},
				true
		}
		lines := strings.Split(chunk[0].Content, "\n")
		if len(lines) > 20 {
			mid := len(lines) / 2
			return []memory.LegacyDoc{{Name: chunk[0].Name + " (part 1)", Content: strings.Join(lines[:mid], "\n")}},
				[]memory.LegacyDoc{{Name: chunk[0].Name + " (part 2)", Content: strings.Join(lines[mid:], "\n")}},
				true
		}
	}
	return nil, nil, false
}

func splitLegacyDocs(docs []memory.LegacyDoc, budget, maxFiles int) [][]memory.LegacyDoc {
	var chunks [][]memory.LegacyDoc
	var cur []memory.LegacyDoc
	curSize := 0
	for _, d := range docs {
		size := len(d.Content) + len(d.Name) + 32
		if len(cur) > 0 && (curSize+size > budget || (maxFiles > 0 && len(cur) >= maxFiles)) {
			chunks = append(chunks, cur)
			cur = nil
			curSize = 0
		}
		cur = append(cur, d)
		curSize += size
	}
	if len(cur) > 0 {
		chunks = append(chunks, cur)
	}
	return chunks
}

func readLegacyWatermarks(path string) (time.Time, map[string]time.Time) {
	data, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, nil
	}
	var legacy struct {
		LastDreamAt       time.Time            `json:"last_dream_at"`
		SessionWatermarks map[string]time.Time `json:"session_watermarks"`
	}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return time.Time{}, nil
	}
	return legacy.LastDreamAt, legacy.SessionWatermarks
}
