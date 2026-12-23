package main

import (
	"testing"

	"github.com/monsterxx03/tachi/config"
	"github.com/stretchr/testify/require"
)

func TestWidePanelWidthBounds(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	svc := &AgentService{}

	svc.SetWidePanelWidth(480)
	require.Equal(t, 480, svc.GetUIState().WidePanelWidth)

	for _, bad := range []int{0, 100, widePanelMinWidth - 1, widePanelMaxWidth + 1, -10} {
		svc.SetWidePanelWidth(bad)
		require.Equal(t, 480, svc.GetUIState().WidePanelWidth)
	}
	svc.SetWidePanelWidth(widePanelMinWidth)
	require.Equal(t, widePanelMinWidth, svc.GetUIState().WidePanelWidth)
	svc.SetWidePanelWidth(widePanelMaxWidth)
	require.Equal(t, widePanelMaxWidth, svc.GetUIState().WidePanelWidth)
}
