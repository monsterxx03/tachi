package main

// The right-side wide panels — the built-in browser and the terminal — share one
// persisted width (desktop_ui.json's widePanelWidth): switching between the two
// must not move the column edge. Same bounds as the frontend's WIDE_PANEL_* (lib.ts).
const (
	widePanelMinWidth = 320
	widePanelMaxWidth = 1600
)

func validWidePanelWidth(px int) bool {
	return px >= widePanelMinWidth && px <= widePanelMaxWidth
}

// SetWidePanelWidth remembers the shared width of the right-side browser and
// terminal panels in desktop_ui.json, refusing out-of-bounds values.
func (s *AgentService) SetWidePanelWidth(px int) {
	if !validWidePanelWidth(px) {
		return
	}
	updateUIState(func(st *uiState) bool {
		if st.WidePanelWidth == px {
			return false
		}
		st.WidePanelWidth = px
		return true
	})
}
