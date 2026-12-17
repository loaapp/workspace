//go:build linux

package sandbox

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The helper makes the threads it will need before it starts the command, so
// that a command that fills the process limit does not leave it unable to
// start one when it needs one: a Go program that cannot dies with a stack of
// its own. The command reads the helper's thread count from its parent's
// /proc entry; no sandbox is needed to run the helper itself.
func TestTheHelperHasItsThreadsBeforeTheCommandStarts(t *testing.T) {
	argv := append(helperArgv(t), "bridge", "--listen", "127.0.0.1:0", "--to", t.TempDir()+"/none.sock", "--",
		"/bin/sh", "-c", `grep '^Threads:' /proc/$PPID/status`)
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	require.NoError(t, err, string(out))
	n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "Threads:")))
	require.NoError(t, err, string(out))
	require.GreaterOrEqual(t, n, SpareThreads, "the helper holds the threads it made before the command started")
}
