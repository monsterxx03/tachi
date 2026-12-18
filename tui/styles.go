package tui

import (
	"charm.land/lipgloss/v2"
)

// Semantic color palette (Catppuccin Macchiato inspired).
const (
	colorCrust    = "#181926"
	colorBase     = "#1E2030"
	colorMantle   = "#24273A"
	colorSurface0 = "#363A4F"
	colorSurface1 = "#494D64"
	colorSurface2 = "#5B6078"
	colorOverlay0 = "#6E738D"
	colorOverlay1 = "#8087A2"
	colorSubtext0 = "#A5ADCB"
	colorSubtext1 = "#B8C0E0"
	colorText     = "#CAD3F5"

	colorBlue     = "#8AADF4"
	colorLavender = "#B7BDF8"
	colorSapphire = "#7DC4E4"
	colorTeal     = "#8BD5CA"
	colorGreen    = "#A6DA95"
	colorYellow   = "#EED49F"
	colorPeach    = "#F5A97F"
	colorRed      = "#ED8796"
	colorMauve    = "#C6A0F6"

	// Subtle tinted surfaces for diffs and cards.
	colorDiffAddBg = "#1F302A"
	colorDiffDelBg = "#342029"
	colorDiffHdrBg = "#25293E"
	colorUserBg    = "#24273A"
	colorErrBg     = "#2E1E26"
)

var (
	// --- Chat message styles ---

	userMsgStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorText)).
			Background(lipgloss.Color(colorUserBg)).
			Border(lipgloss.ThickBorder(), false, false, false, true).
			BorderForeground(lipgloss.Color(colorSapphire)).
			BorderBackground(lipgloss.Color(colorUserBg)).
			Padding(0, 1)

	userPromptGlyphStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSapphire)).
				Background(lipgloss.Color(colorUserBg)).
				Bold(true)

	assistantMsgStyle = lipgloss.NewStyle().
				PaddingLeft(2)

	dimStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorOverlay0))

	subtextStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorSubtext0))

	boldStyle = lipgloss.NewStyle().
			Bold(true)

	// --- Thinking styles ---

	thinkingStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorOverlay1)).
			Italic(true)

	thinkingRailStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSurface2))

	thinkingHeaderStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorLavender)).
				Italic(true)

	// --- /btw side-note styles ---
	//
	// The note is the one block in the timeline that is NOT a turn: a mauve rail and a label
	// are what make it read as an aside at a glance, while the answer itself keeps the normal
	// text colour so it stays readable.
	btwRailStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorMauve))

	btwHeaderStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorMauve)).
			Bold(true)

	btwQuestionStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSubtext1)).
				Italic(true)

	thinkingViewHeaderStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorLavender)).
				Background(lipgloss.Color(colorMantle)).
				Bold(true).
				Padding(0, 1)

	thinkingViewBodyStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSubtext0))

	// --- Tool call & process group styles ---

	toolCallStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorPeach)).
			Bold(true)

	toolResultOKStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorGreen))

	toolResultErrStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorRed))

	toolSubagentStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorMauve)).
				Bold(true)

	toolTreeGuideStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSurface1))

	processFoldBarStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSubtext0))

	processFoldIconStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorBlue))

	processFoldHintStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSurface2))

	// --- Error / notice / pending styles ---

	errorBlockStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorRed)).
			Background(lipgloss.Color(colorErrBg)).
			Border(lipgloss.ThickBorder(), false, false, false, true).
			BorderForeground(lipgloss.Color(colorRed)).
			BorderBackground(lipgloss.Color(colorErrBg)).
			Padding(0, 1)

	pendingMsgStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorOverlay1)).
			Italic(true).
			PaddingLeft(2)

	pendingBadgeStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorYellow)).
				Bold(true)

	compactDoneStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorTeal)).
				Italic(true).
				PaddingLeft(2)

	oneoffNoteStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorOverlay0)).
			PaddingLeft(2)

	// --- Confirmation & Diff card styles ---

	confirmStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color(colorYellow))

	confirmKeyAllowStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorCrust)).
				Background(lipgloss.Color(colorGreen)).
				Bold(true).
				Padding(0, 1)

	confirmKeyAlwaysStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorCrust)).
				Background(lipgloss.Color(colorPeach)).
				Bold(true).
				Padding(0, 1)

	confirmKeyDenyStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorCrust)).
				Background(lipgloss.Color(colorRed)).
				Bold(true).
				Padding(0, 1)

	confirmLabelStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorText)).
				Bold(true)

	toolConfirmStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(lipgloss.Color(colorPeach)).
				Padding(0, 1)

	confirmCardTitleStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorPeach)).
				Bold(true)

	// --- Plan card styles ---

	planCardStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color(colorSurface2)).
			Padding(0, 1)

	planTitleStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorText)).
			Bold(true)

	planIconStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorSapphire)).
			Bold(true)

	planBarFillStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorGreen))

	planBarEmptyStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSurface1))

	planStepDoneIconStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorGreen))

	planStepDoneTextStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorOverlay0))

	planStepActiveIconStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSapphire)).
				Bold(true)

	planStepActiveTextStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorText)).
				Bold(true)

	planStepPendingIconStyle = lipgloss.NewStyle().
					Foreground(lipgloss.Color(colorOverlay0))

	planStepPendingTextStyle = lipgloss.NewStyle().
					Foreground(lipgloss.Color(colorSubtext0))

	diffDeletedStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorRed)).
				Background(lipgloss.Color(colorDiffDelBg))

	diffAddedStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorGreen)).
			Background(lipgloss.Color(colorDiffAddBg))

	diffContextStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSubtext0))

	diffHeaderStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorBlue)).
			Background(lipgloss.Color(colorDiffHdrBg)).
			Bold(true)

	// --- Layout divider & Input styles ---

	dividerRuleStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSurface1))

	dividerActiveStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorBlue))

	dividerConfirmStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorPeach))

	dividerScrollBadgeStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorYellow)).
				Bold(true)

	dividerActivityStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorBlue))

	dividerHintStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorOverlay0))

	inputStyle = lipgloss.NewStyle().
			PaddingLeft(1)

	inputPromptActiveStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSapphire)).
				Bold(true)

	inputPromptBusyStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorYellow)).
				Bold(true)

	completionSelectedStyle = lipgloss.NewStyle().
				Background(lipgloss.Color(colorSurface0)).
				Foreground(lipgloss.Color(colorText)).
				Bold(true)

	completionNormalStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorOverlay1))

	// --- Welcome screen styles ---

	welcomeBrandStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorBlue)).
				Bold(true)

	welcomeSubtitleStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorOverlay1))

	welcomeBoxStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color(colorSurface1)).
			Padding(1, 2)

	welcomeKeyStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorSapphire)).
			Bold(true)

	welcomeLabelStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorOverlay0))

	welcomeValueStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSubtext1))

	// --- StatusBar styles ---

	statusBarStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorOverlay1)).
			Background(lipgloss.Color(colorCrust))

	statusBrandStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorText)).
				Background(lipgloss.Color(colorCrust)).
				Bold(true)

	statusSepStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorSurface1)).
			Background(lipgloss.Color(colorCrust))

	statusProviderStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSubtext1)).
				Background(lipgloss.Color(colorCrust))

	stateIdleStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorGreen)).
			Background(lipgloss.Color(colorCrust))

	stateWaitingStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorYellow)).
				Background(lipgloss.Color(colorCrust))

	stateStreamingStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorBlue)).
				Background(lipgloss.Color(colorCrust))

	stateConfirmStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorPeach)).
				Background(lipgloss.Color(colorCrust))

	selectModeStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color(colorCrust)).
			Background(lipgloss.Color(colorYellow)).
			Padding(0, 1)

	usageNormalStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorGreen)).
				Background(lipgloss.Color(colorCrust))

	usageWarnStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorYellow)).
			Background(lipgloss.Color(colorCrust))

	usageHighStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorRed)).
			Background(lipgloss.Color(colorCrust))

	usageMeterTrackStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSurface1)).
				Background(lipgloss.Color(colorCrust))

	// Live output-rate (TPS) indicator in the statusbar right half.
	tpsFastStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorGreen)).
			Background(lipgloss.Color(colorCrust))

	tpsNormalStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorYellow)).
			Background(lipgloss.Color(colorCrust))

	tpsSlowStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorRed)).
			Background(lipgloss.Color(colorCrust))

	// Frozen TPS value (paused between generation segments).
	tpsPausedStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorOverlay0)).
			Background(lipgloss.Color(colorCrust))

	// Session cost indicator (¥) in the statusbar right half.
	costStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorPeach)).
			Background(lipgloss.Color(colorCrust))

	sessionInfoStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSubtext0)).
				Background(lipgloss.Color(colorCrust))

	pendingCountStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorYellow)).
				Background(lipgloss.Color(colorCrust)).
				Bold(true)

	reviewBadgeStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorMauve)).
				Background(lipgloss.Color(colorCrust)).
				Bold(true)

	thinkingBadgeStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorLavender)).
				Background(lipgloss.Color(colorCrust)).
				Italic(true)

	mcpConnectingStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorYellow)).
				Background(lipgloss.Color(colorCrust)).
				Italic(true)

	mcpReadyStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorGreen)).
			Background(lipgloss.Color(colorCrust))

	mcpErrorStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorRed)).
			Background(lipgloss.Color(colorCrust)).
			Italic(true)

	// --- MCP overlay styles ---

	mcpOverlayBorder = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(lipgloss.Color(colorBlue)).
				Padding(1, 2)

	mcpOverlayTitle = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorBlue)).
			Bold(true)

	mcpOverlayHint = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorOverlay0))

	mcpToolHeader = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorPeach))

	mcpToolName = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorMauve))

	mcpServerConnected = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorGreen))

	mcpServerDisconnected = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorRed))

	mcpServerSelected = lipgloss.NewStyle().
				Background(lipgloss.Color(colorSurface0)).
				Foreground(lipgloss.Color(colorText))

	mcpStatusOK = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorGreen))

	mcpStatusWarn = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorYellow))

	// MCP tool detail styles
	mcpDetailColHeader = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSurface2)).
				Bold(true)

	mcpDetailFieldName = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorSapphire))

	mcpDetailFieldType = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorGreen))

	mcpDetailFieldDesc = lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorOverlay1))
)
