//go:build !windows

package homeci

import (
	"strings"
	"testing"
	"time"
)

func TestRunShownPutsTheOutputOnTheTerminal(t *testing.T) {
	terminal := captureLog(t)
	err := runShown(time.Minute, nil, "sh", "-c", "echo 42%; echo pull failed >&2; exit 3")
	// The two streams are copied separately, so their order can vary.
	if got := terminal.String(); got != "42%\npull failed\n" && got != "pull failed\n42%\n" {
		t.Fatalf("terminal = %q", got)
	}
	if err == nil || !strings.HasSuffix(err.Error(), "exit status 3: pull failed") {
		t.Fatalf("error = %v", err)
	}
	if err := runShown(time.Minute, nil, "true"); err != nil {
		t.Fatal(err)
	}
}
