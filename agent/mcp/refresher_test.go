package mcp

import (
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/pkg/logger"
)

func TestApplyToolDelta_RemovesFullPrefixedToolName(t *testing.T) {
	mgr := &Manager{
		pool:       NewDeferredPool(),
		sets:       make(map[string]*DiscoveredSet),
		toolCache:  newToolListCache(),
		serverCfgs: make(map[string]config.MCPServerConfig),
		logger:     logger.Default(),
	}

	makeTool := func(name string) MCPTool {
		return MCPTool{
			serverName: "alpha",
			serverTool: &mcp.Tool{Name: name, Description: "desc " + name},
			manager:    mgr,
		}
	}

	keepTool := makeTool("keep_me")
	goneTool := makeTool("remove_me")

	// Seed pool, discovered set, and cache snapshot with both tools.
	mgr.pool.Add(NewDeferredToolFromMCPTool(keepTool, ""))
	mgr.pool.Add(NewDeferredToolFromMCPTool(goneTool, ""))
	ds := NewDiscoveredSet("")
	ds.Add(keepTool.Name())
	ds.Add(goneTool.Name())
	mgr.sets["sess-1"] = ds
	mgr.toolCache.Snapshot("alpha", []MCPTool{keepTool, goneTool})

	// Next refresh drops goneTool.
	remaining := []MCPTool{keepTool}
	delta := mgr.toolCache.Diff("alpha", remaining)
	if len(delta.Removed) != 1 || delta.Removed[0] != goneTool.Name() {
		t.Fatalf("delta.Removed = %v, want [%q]", delta.Removed, goneTool.Name())
	}

	mgr.applyToolDelta("alpha", delta, remaining)

	if mgr.pool.Get(goneTool.Name()) != nil {
		t.Errorf("removed tool %q still present in DeferredPool", goneTool.Name())
	}
	if mgr.pool.Get(keepTool.Name()) == nil {
		t.Errorf("kept tool %q unexpectedly removed from DeferredPool", keepTool.Name())
	}
	if ds.Contains(goneTool.Name()) {
		t.Errorf("removed tool %q still present in DiscoveredSet", goneTool.Name())
	}
	if !ds.Contains(keepTool.Name()) {
		t.Errorf("kept tool %q unexpectedly removed from DiscoveredSet", keepTool.Name())
	}
}

func TestManager_MigrateDiscoveredCopiesToolsAcrossCompaction(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	mgr := &Manager{
		pool:       NewDeferredPool(),
		sets:       make(map[string]*DiscoveredSet),
		toolCache:  newToolListCache(),
		serverCfgs: make(map[string]config.MCPServerConfig),
		logger:     logger.Default(),
	}

	oldSet := mgr.SetFor("old-sess")
	oldSet.Add("mcp__alpha__search")
	oldSet.Add("mcp__alpha__fetch")

	mgr.MigrateDiscovered("old-sess", "new-sess")

	newSet := mgr.SetFor("new-sess")
	if !newSet.Contains("mcp__alpha__search") || !newSet.Contains("mcp__alpha__fetch") {
		t.Fatalf("migrated set missing tools: %v", newSet.List())
	}
}
