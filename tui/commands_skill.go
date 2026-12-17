package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/monsterxx03/tachi/agent"
	cmds "github.com/monsterxx03/tachi/agent/commands"
	"github.com/monsterxx03/tachi/agent/skill"
	"github.com/monsterxx03/tachi/llm"
)

func (m *Model) handleSkillCommand() tea.Cmd {
	store := m.agent.SkillStore()
	if store == nil {
		m.chatview.AddMessage(chatMessage{
			Role:    "assistant",
			Content: "Skill system not available",
		})
		return nil
	}

	parts := strings.Fields(m.subcommandInput)
	sub := ""
	if len(parts) > 1 {
		sub = parts[1]
	}

	switch sub {
	case "", "list":
		metas := store.List()
		m.chatview.AddMessage(chatMessage{
			Role:    "assistant",
			Content: cmds.FormatSkillList(metas),
		})
		return nil

	case "reload":
		// Re-create the store to pick up new/modified skills
		m.agent.ReloadSkills()
		m.refreshSkillCompletions()
		metas := m.agent.SkillStore().List()
		m.chatview.AddMessage(chatMessage{
			Role:    "assistant",
			Content: fmt.Sprintf("Skills reloaded — %d skill(s) found", len(metas)),
		})
		return nil

	default:
		// /skill <name> [args] — activate a specific skill
		extraArgs := ""
		if len(parts) > 2 {
			extraArgs = strings.Join(parts[2:], " ")
		}
		name := sub
		if canonical, ok := store.ResolveCommand(sub); ok {
			name = canonical
		}
		return m.sendSkillMessage(name, extraArgs)
	}
}

// sendSkillMessage activates a skill and sends its instructions as a user message.
// skillName is the skill to activate. extraArgs are additional text from the
// command line (e.g., "main.go" from "/code-review main.go").
// If the skill is already active in this session, only a short directive
// message is injected (the full skill body is already in context).
func (m *Model) sendSkillMessage(skillName string, extraArgs string) tea.Cmd {
	extraArgs = strings.TrimSpace(extraArgs)
	expandedArgs := extraArgs
	var pendingImages []llm.ContentPart
	if extraArgs != "" {
		expanded := m.ExpandAtReferences(extraArgs)
		expandedArgs = expanded.Text
		pendingImages = expanded.Images
	}

	var msg string
	if m.agent.IsSkillActive(skillName) {
		// Skill body already in conversation context — send directive only.
		msg = skill.BuildDirectiveMessage(skillName, expandedArgs)
	} else {
		var err error
		msg, err = m.agent.ActivateSkill(skillName, expandedArgs)
		if err != nil {
			m.chatview.AddMessage(chatMessage{
				Role:    "assistant",
				Content: fmt.Sprintf("Skill **%s** not found. Use `/skill` to see available skills.", skillName),
			})
			return nil
		}
	}

	display := "/" + skillName
	if extraArgs != "" {
		display += " " + extraArgs
	}

	// Add the activation message as a system-style user message
	m.chatview.AddMessage(chatMessage{
		Role:    "user",
		Content: display,
	})

	m.setState(stateWaiting)
	m.chatview.ResetStreaming()
	m.thinkingView.Reset()
	m.thinkingMode = false

	ctx := m.startTurn()

	m.steerCh = make(chan agent.SteerInput, 1)
	ropts := []agent.RunOption{
		agent.WithSteerChannel(m.steerCh),
		agent.WithDisplayUserMessage(display),
	}
	if len(pendingImages) > 0 {
		ropts = append(ropts, agent.WithPendingImages(pendingImages))
	}
	if delegator := m.delegator(); delegator != nil {
		ropts = append(ropts, agent.WithDelegation(delegator))
	}

	m.eventCh = m.agent.RunConversationStream(ctx, m.history, msg, m.systemPrompt, m.chatOpts, ropts...)

	return tea.Batch(
		m.statusbar.Tick(),
		m.nextEvent(),
	)
}
