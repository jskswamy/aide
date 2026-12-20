package installtest

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func TestInstallScriptBetaTagParsers(t *testing.T) {
	scriptPath := filepath.Join("..", "scripts", "test-install.sh")
	cmd := exec.Command("sh", scriptPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("scripts/test-install.sh failed: %v\n%s", err, string(out))
	}
	t.Logf("%s", string(out))
}
