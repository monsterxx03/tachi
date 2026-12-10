package manager

import (
	"context"
	"testing"

	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/pkg/logger"
)

// Title generation switched off in config means channels get no titles at all:
// the injected generator must say so ("") instead of spending a call, and the
// channel falls back to its own rule. The empty-source case is the same answer.
func TestTitleGeneratorQuietWhenDisabledOrEmpty(t *testing.T) {
	off := false
	m := &Manager{
		cfg:    &config.Config{TitleGeneration: &off},
		logger: logger.New("test.channel"),
	}
	gen := m.titleGenerator()

	if got := gen(context.Background(), "看下这个"); got != "" {
		t.Errorf("title_generation: false = %q, want no title", got)
	}

	on := true
	m.cfg = &config.Config{TitleGeneration: &on}
	if got := m.titleGenerator()(context.Background(), "   "); got != "" {
		t.Errorf("empty source = %q, want no title", got)
	}
}
