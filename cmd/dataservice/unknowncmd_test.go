package main

import (
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUnknownCommandHelper is not a test: it is main() run in a child process
// with the argument the parent passes in UNKNOWN_CMD_ARG.
func TestUnknownCommandHelper(t *testing.T) {
	arg := os.Getenv("UNKNOWN_CMD_ARG")
	if arg == "" {
		t.Skip("helper for TestAnUnknownCommandExitsInsteadOfStartingTheService")
	}
	os.Args = []string{"dataservice", arg}
	main()
}

func TestAnUnknownCommandExitsInsteadOfStartingTheService(t *testing.T) {
	for _, arg := range []string{"no-such-command", "-flag", "purgecache"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestUnknownCommandHelper$")
		cmd.Env = append(os.Environ(), "UNKNOWN_CMD_ARG="+arg, "DATA_DIR="+t.TempDir())
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		require.ErrorAs(t, err, &exit, "%s: %s", arg, out)
		assert.NotZero(t, exit.ExitCode(), arg)
		assert.Contains(t, string(out), "unknown command", arg)
	}
}
