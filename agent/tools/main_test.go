package tools

import (
	"os"
	"testing"

	"github.com/monsterxx03/tachi/config"
)

// TestMain points the process-global tachi home at a throwaway directory for the whole test
// binary, and removes it afterwards so tests never write into the real ~/.tachi.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "tachi-tools-test-home-")
	if err != nil {
		panic("cannot create the test home: " + err.Error())
	}
	config.SetBaseDir(dir)

	code := m.Run()

	config.SetBaseDir("")
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
