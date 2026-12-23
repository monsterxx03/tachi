package main

import (
	"testing"

	"github.com/monsterxx03/tachi/computer"
)

func TestGetComputerStatusMirrorsPackage(t *testing.T) {
	st := computer.Status()
	vo := (&AgentService{}).GetComputerStatus()
	if vo.Supported != computer.Available() {
		t.Errorf("supported = %v, want %v", vo.Supported, computer.Available())
	}
	if vo.Accessibility != st.Accessibility || vo.ScreenCapture != st.ScreenCapture {
		t.Errorf("status = %+v, want %+v", vo, st)
	}
}

func TestOpenComputerPermissionRejectsUnknownKind(t *testing.T) {
	if err := (&AgentService{}).OpenComputerPermission("nope"); err == nil {
		t.Fatal("an unknown permission kind must be refused, not opened")
	}
}
