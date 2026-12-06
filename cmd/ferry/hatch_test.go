package main

import (
	"testing"

	"github.com/ZahakJ/ferry/internal/policy"
)

// --allow-classical counts only before the subcommand; anywhere else it is
// an ordinary argument (a message text, a file name from a glob).
func TestAllowClassicalOnlyBeforeCommand(t *testing.T) {
	t.Setenv("FERRY_HOME", t.TempDir())
	defer policy.SetAllowClassical(false)
	run([]string{"version", "--allow-classical"})
	if policy.AllowClassical() {
		t.Fatal("--allow-classical after the subcommand turned the hatch on")
	}
	if code := run([]string{"--allow-classical", "version"}); code != exitOK || !policy.AllowClassical() {
		t.Fatal("--allow-classical before the subcommand ignored", code)
	}
}

// Long-running commands never take the hatch.
func TestAllowClassicalRefusedForLongRunning(t *testing.T) {
	t.Setenv("FERRY_HOME", t.TempDir())
	defer policy.SetAllowClassical(false)
	for _, c := range []string{"up", "mcp"} {
		policy.SetAllowClassical(false)
		if code := run([]string{"--allow-classical", c}); code != exitUsage {
			t.Fatalf("%s accepted --allow-classical (exit %d)", c, code)
		}
	}
}
