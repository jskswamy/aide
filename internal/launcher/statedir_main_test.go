package launcher

import (
	"os"
	"testing"
)

// TestMain keeps state files under each test's HOME: an
// XDG_STATE_HOME exported by the developer's shell would otherwise
// send them to the real state directory. Tests that do not set HOME
// themselves get an empty one, so a launch never writes into the
// developer's real home (rtk's per-profile dir, for one).
func TestMain(m *testing.M) {
	_ = os.Unsetenv("AIDE_SANDBOX")
	_ = os.Unsetenv("XDG_STATE_HOME")
	home, err := os.MkdirTemp("", "aide-launcher-home-")
	if err != nil {
		panic(err)
	}
	_ = os.Setenv("HOME", home)
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}
