package manager

import (
	"context"
	"strings"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/llm"
)

// titleGenerator returns the function handed to channel.TitleGeneratorChannel
// implementations: the title provider's name for a source text, or "" when
// title generation is switched off, the provider cannot be resolved, or the
// call fails — the channel then applies its own rule (Wave truncates the
// first line of the message).
//
// Resolution happens per call rather than once at wiring: a channel lives as
// long as the process, and the settings page can point title_provider at a
// different model between two topics — a provider cached at wiring time would
// keep naming conversations with the model the process started with.
func (m *Manager) titleGenerator() func(ctx context.Context, source string) string {
	return func(ctx context.Context, source string) string {
		if m.cfg == nil || strings.TrimSpace(source) == "" {
			return ""
		}
		if m.cfg.TitleGeneration != nil && !*m.cfg.TitleGeneration {
			return ""
		}

		p := m.defaultResolvedProvider.Provider
		if m.cfg.TitleProvider != "" {
			rp, err := llm.BuildProvider(m.cfg, m.cfg.TitleProvider)
			if err != nil {
				// Same shape as the agent's own title provider: log and fall
				// back to the main model rather than losing titles entirely.
				m.logger.Info(context.Background(), "channel: title provider not found, falling back to main model",
					"provider", m.cfg.TitleProvider)
			} else {
				p = rp.Provider
			}
		}
		// The manager's own provider resolution skips the wrapping an agent
		// build does, so titles would otherwise be the one kind of call the
		// usage ledger never sees. Idempotent; a no-op on an already-wrapped p.
		p = agent.WrapProviderForUsage(p, m.cfg)

		title, err := agent.GenerateTitle(ctx, p, source, "")
		if err != nil {
			m.logger.Error(ctx, "channel: title generation failed", err)
			return ""
		}
		if title == "" {
			m.logger.Info(ctx, "channel: title provider returned an empty title")
			return ""
		}
		m.logger.Info(ctx, "channel: generated title", "title", title)
		return title
	}
}
