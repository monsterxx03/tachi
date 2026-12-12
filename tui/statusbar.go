package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/strutil"
)

type StatusBar struct {
	width         int
	providerInfo  string
	state         state
	totalUsage    *llm.Usage
	cost          float64 // session cost in CNY, accumulated by the Model
	contextWindow int64
	copyMode      bool
	spinner       spinner.Model
	sessionTitle  string
	sessionID     string
	pendingCount  int
	mcpReady      bool   // true when MCP async init completes
	mcpEnabled    bool   // true when MCP servers are configured
	mcpError      string // non-empty when MCP async init had errors
	compacting    bool   // true when auto-compaction is in progress
	reviewBadge   string // multi-round /review indicator (e.g. "⚔️ 挑战者 2/5"); empty when not reviewing
	thinkingLevel string // current thinking level ("none"/"low"/.../"max"/"default"); empty = not shown
	// Live output-rate tracking (tokens per second). tpsTokens accumulates
	// estimated output tokens from text deltas; tpsStart is the zero time of
	// the current generation segment (set on first delta). Reset at tool-call
	// boundaries and when the turn ends — the last computed rate is frozen
	// into lastTPS so the status bar shows it dimmed (paused) until the next
	// segment starts.
	tpsTokens int64
	tpsStart  time.Time
	lastTPS   int64
}

const (
	maxSessionTitleLen = 28

	// TPS color-tier thresholds (tokens per second): below normal = red
	// (slow, e.g. reasoning models), normal→fast = yellow, fast+ = green.
	tpsNormalThreshold = 60
	tpsFastThreshold   = 200

	// Width of the mini context-window usage bar in cells.
	contextMeterWidth = 6
)

// statusbarTruncStyle performs true truncation (lipgloss MaxWidth) as opposed
// to statusBarStyle's Width(), which word-wraps.
var statusbarTruncStyle = lipgloss.NewStyle()

func NewStatusBar(providerInfo string, contextWindow int64) StatusBar {
	sp := spinner.New(spinner.WithSpinner(spinner.Dot))
	return StatusBar{providerInfo: providerInfo, contextWindow: contextWindow, spinner: sp}
}

func (s *StatusBar) SetWidth(w int) { s.width = w }
func (s *StatusBar) SetState(st state) {
	s.state = st
	if st != stateStreaming {
		// Leaving a streaming segment: never let a stale live TPS linger
		// (covers turn end, cancel, error, and idle transitions).
		s.ResetTPS()
	}
}
func (s *StatusBar) SetUsage(u *llm.Usage)           { s.totalUsage = u }
func (s *StatusBar) SetCost(c float64)               { s.cost = c }
func (s *StatusBar) SetCopyMode(b bool)              { s.copyMode = b }
func (s *StatusBar) SetProviderInfo(info string)     { s.providerInfo = info }
func (s *StatusBar) SetContextWindow(cw int64)       { s.contextWindow = cw }
func (s *StatusBar) SetSessionInfo(title, id string) { s.sessionTitle = title; s.sessionID = id }
func (s *StatusBar) ProviderInfo() string            { return s.providerInfo }

func (s *StatusBar) SetPendingCount(n int) { s.pendingCount = n }

// SpinnerFrame returns the current unstyled spinner glyph so sibling bars
// (e.g. the input divider) stay visually synchronized with the statusbar.
func (s *StatusBar) SpinnerFrame() string {
	return strings.TrimSpace(s.spinner.View())
}

// AddStreamedOutput accumulates estimated output tokens (text AND thinking
// deltas) for the live TPS display.
func (s *StatusBar) AddStreamedOutput(text string) {
	if text == "" {
		return
	}
	if s.tpsStart.IsZero() {
		s.tpsStart = time.Now()
	}
	s.tpsTokens += agent.EstimateTokenCount(text)
}

// ResetTPS clears the live tokens-per-second tracking (tool-call boundary or
// turn end), freezing the last computed rate into lastTPS.
func (s *StatusBar) ResetTPS() {
	if tps := s.currentTPS(); tps > 0 {
		s.lastTPS = tps
	}
	s.tpsTokens = 0
	s.tpsStart = time.Time{}
}

// ClearTPS fully clears the live-rate state including the frozen last rate.
func (s *StatusBar) ClearTPS() {
	s.ResetTPS()
	s.lastTPS = 0
}

// currentTPS returns the live output rate in tokens/sec, or 0 when no
// generation segment is active or it has run less than a second.
func (s *StatusBar) currentTPS() int64 {
	if s.tpsTokens <= 0 || s.tpsStart.IsZero() {
		return 0
	}
	elapsed := time.Since(s.tpsStart)
	if elapsed < time.Second {
		return 0 // avoid wild spikes from the first instants
	}
	return int64(float64(s.tpsTokens) / elapsed.Seconds())
}

// hasTPS reports whether any TPS value would currently be rendered.
func (s *StatusBar) hasTPS() bool {
	return s.currentTPS() > 0 || s.lastTPS > 0
}

func (s *StatusBar) SetMCPReady(v bool)   { s.mcpReady = v }
func (s *StatusBar) SetMCPEnabled(v bool) { s.mcpEnabled = v }
func (s *StatusBar) SetMCPError(v string) { s.mcpError = v }
func (s *StatusBar) SetCompacting(v bool) { s.compacting = v }
func (s *StatusBar) SetReviewBadge(b string) {
	s.reviewBadge = b
}
func (s *StatusBar) ClearReviewBadge() { s.reviewBadge = "" }

// SetThinkingLevel sets the thinking-level indicator text (e.g. "high",
// "none", "default"). Empty hides the indicator.
func (s *StatusBar) SetThinkingLevel(level string) { s.thinkingLevel = level }

func (s *StatusBar) Tick() tea.Cmd { return s.spinner.Tick }

func (s *StatusBar) Update(msg spinner.TickMsg) tea.Cmd {
	var cmd tea.Cmd
	s.spinner, cmd = s.spinner.Update(msg)
	return cmd
}

func (s StatusBar) View() string {
	var dot string
	switch s.state {
	case stateIdle:
		dot = stateIdleStyle.Render("●")
	case stateWaiting:
		dot = stateWaitingStyle.Render(strings.TrimSpace(s.spinner.View()))
	case stateStreaming:
		dot = stateStreamingStyle.Render(strings.TrimSpace(s.spinner.View()))
	case stateSelectingModel, stateSelectingSession:
		dot = stateWaitingStyle.Render("●")
	case stateAwaitingConfirmation, stateAskUserQuestion:
		dot = stateConfirmStyle.Render("●")
	}

	sep := statusSepStyle.Render(" │ ")
	sp := statusBarStyle.Render(" ")

	// Build right half first so we know exact budget available for the left half.
	var right string
	if (s.totalUsage != nil && s.totalUsage.LastInputTokens > 0) || s.hasTPS() {
		right = s.buildUsageRight()
	}
	rightW := lipgloss.Width(right)
	availLeft := max(s.width-rightW, 0)

	// Priority-ordered segments on the left side:
	//   1. Brand: " ● tachi" (always shown)
	//   2. Critical modal/activity badges: SELECT, compacting, pending, review
	//   3. Model + thinking level
	//   4. MCP status compact pill
	//   5. Session title · #shortID (drops or shrinks gracefully first on narrow screens)
	brand := sp + dot + sp + statusBrandStyle.Render("tachi")

	var criticalSegs []string
	if s.copyMode {
		criticalSegs = append(criticalSegs, selectModeStyle.Render("SELECT"))
	}
	if s.compacting {
		criticalSegs = append(criticalSegs, mcpConnectingStyle.Render("compacting…"))
	}
	if s.pendingCount > 0 {
		criticalSegs = append(criticalSegs, pendingCountStyle.Render(fmt.Sprintf("⏳ %d pending", s.pendingCount)))
	}
	if s.reviewBadge != "" {
		criticalSegs = append(criticalSegs, reviewBadgeStyle.Render(s.reviewBadge))
	}

	var modelSeg string
	if s.providerInfo != "" {
		modelSeg = statusProviderStyle.Render(s.providerInfo)
	}
	if s.thinkingLevel != "" {
		if modelSeg != "" {
			modelSeg += sp
		}
		modelSeg += thinkingBadgeStyle.Render("think:" + s.thinkingLevel)
	}

	var mcpSeg string
	if s.mcpEnabled && !s.mcpReady {
		mcpSeg = mcpConnectingStyle.Render("MCP …")
	} else if s.mcpEnabled && s.mcpReady && s.mcpError != "" {
		mcpSeg = mcpErrorStyle.Render("MCP ✗ " + s.mcpError)
	} else if s.mcpEnabled && s.mcpReady {
		mcpSeg = mcpReadyStyle.Render("MCP ✓")
	}

	// Assemble left side, respecting availLeft without chopping off critical badges.
	left := brand
	for _, seg := range criticalSegs {
		left += sep + seg
	}

	// Optional session segment (only included if enough space remains after model + mcp).
	var sessionSeg string
	if s.sessionID != "" {
		title := s.sessionTitle
		if title == "" {
			title = "(untitled)"
		}
		id := s.sessionID
		if idx := strings.LastIndex(id, "-"); idx >= 0 && idx+1 < len(id) {
			id = id[idx+1:]
		}
		// Compute how much room is left for session info if model + mcp are shown.
		reserved := lipgloss.Width(left)
		if modelSeg != "" {
			reserved += lipgloss.Width(sep) + lipgloss.Width(modelSeg)
		}
		if mcpSeg != "" {
			reserved += lipgloss.Width(sep) + lipgloss.Width(mcpSeg)
		}
		// Budget for " · <title> · #<id>"
		idPart := " · #" + id
		budget := availLeft - reserved - len(idPart) - 4
		if budget >= 8 {
			maxTitle := min(maxSessionTitleLen, budget)
			truncTitle := strutil.TruncateFitted(title, maxTitle)
			sessionSeg = sessionInfoStyle.Render(fmt.Sprintf("· %s%s", truncTitle, idPart))
		} else if availLeft-reserved >= len(id)+5 {
			sessionSeg = sessionInfoStyle.Render("#" + id)
		}
	}

	if sessionSeg != "" {
		left += sp + sessionSeg
	}
	if modelSeg != "" {
		left += sep + modelSeg
	}
	if mcpSeg != "" {
		if s.width <= 0 || lipgloss.Width(left)+lipgloss.Width(sep)+lipgloss.Width(mcpSeg) <= availLeft {
			left += sep + mcpSeg
		}
	}

	// Final safety clamp when terminal is extremely narrow.
	if s.width > 0 && lipgloss.Width(left) > availLeft {
		left = statusbarTruncStyle.MaxWidth(availLeft).Render(left)
	}

	gap := max(s.width-lipgloss.Width(left)-rightW, 0)
	filler := statusBarStyle.Render(strings.Repeat(" ", gap))
	return statusBarStyle.Width(s.width).Render(left + filler + right)
}

// truncateTitle returns the session title truncated to no more than
// maxSessionTitleLen display columns.
func (s StatusBar) truncateTitle(title string) string {
	return strutil.TruncateFitted(title, maxSessionTitleLen)
}

func (s StatusBar) buildUsageRight() string {
	var parts []string
	sp := statusBarStyle.Render(" ")

	// Live or paused TPS
	if tps := s.currentTPS(); tps > 0 {
		parts = append(parts, tpsStyleFor(tps).Render(strutil.FormatTPS(tps)))
	} else if s.lastTPS > 0 {
		parts = append(parts, tpsPausedStyle.Render(strutil.FormatTPS(s.lastTPS)))
	}

	// Context usage: mini 6-cell progress meter + percentage
	if s.totalUsage != nil && s.totalUsage.LastInputTokens > 0 && s.contextWindow > 0 {
		pct := float64(s.totalUsage.LastInputTokens) / float64(s.contextWindow) * 100
		meter := renderContextMeter(pct)
		parts = append(parts, meter+sp+usageColorStyle(pct).Render(formatPercent(pct)))
	}

	// Session cost (CNY)
	if s.cost > 0 {
		parts = append(parts, costStyle.Render(fmt.Sprintf("¥%.3f", s.cost)))
	}

	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, sp) + sp
}

// renderContextMeter renders a compact 6-cell visual progress bar (e.g. ████░░)
// colored according to the context usage threshold.
func renderContextMeter(pct float64) string {
	clamped := pct
	if clamped < 0 {
		clamped = 0
	}
	if clamped > 100 {
		clamped = 100
	}
	filled := int((clamped/100)*contextMeterWidth + 0.5)
	if clamped > 0 && filled == 0 {
		filled = 1
	}
	if filled > contextMeterWidth {
		filled = contextMeterWidth
	}
	empty := contextMeterWidth - filled
	return usageColorStyle(pct).Render(strings.Repeat("█", filled)) +
		usageMeterTrackStyle.Render(strings.Repeat("░", empty))
}

func tpsStyleFor(tps int64) lipgloss.Style {
	switch {
	case tps >= tpsFastThreshold:
		return tpsFastStyle
	case tps >= tpsNormalThreshold:
		return tpsNormalStyle
	default:
		return tpsSlowStyle
	}
}

func usageColorStyle(pct float64) lipgloss.Style {
	switch {
	case pct >= 80:
		return usageHighStyle
	case pct >= 50:
		return usageWarnStyle
	default:
		return usageNormalStyle
	}
}

func formatPercent(pct float64) string {
	if pct >= 99.95 {
		return "~100%"
	}
	return fmt.Sprintf("%.0f%%", pct)
}
