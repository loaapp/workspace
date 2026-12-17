//go:build darwin

package engine_test

import (
	"bytes"
	"os"
	"os/exec"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

var (
	platformProbe     sync.Once
	platformShowsEnvs bool
)

// platformShowsASystemProgramsEnvironment says whether this kernel answers a
// system program's environment (kern.procargs2, the call the engine's look
// makes). A normal Mac with System Integrity Protection on leaves it out, so
// the engine's marker cannot find /bin/bash and a detached one outlives its
// command, which is the documented limit the escaped-child tests hold. Where
// the environment is shown (an image with SIP off, as GitHub's hosted macOS
// images may be: unconfirmed) the marker finds it and the engine ends it. The
// probe runs once and logs its answer, so that a log says which half of the
// rule a run held.
func platformShowsASystemProgramsEnvironment(t *testing.T) bool {
	t.Helper()
	platformProbe.Do(func() {
		const mark = "LOA_WORKSPACE_PROBE=visible"
		cmd := exec.Command("/bin/sleep", "30")
		cmd.Env = append(os.Environ(), mark)
		if err := cmd.Start(); err != nil {
			t.Fatalf("the probe could not start /bin/sleep: %v", err)
		}
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
		raw, err := unix.SysctlRaw("kern.procargs2", cmd.Process.Pid)
		if err != nil {
			t.Fatalf("the probe could not read kern.procargs2 of its own child: %v", err)
		}
		platformShowsEnvs = bytes.Contains(raw, []byte(mark))
	})
	t.Logf("kern.procargs2 shows a system program's environment on this machine: %v (a detached /bin/bash %s its command's end where the marker is the only look)",
		platformShowsEnvs, map[bool]string{true: "does not outlive", false: "outlives"}[platformShowsEnvs])
	return platformShowsEnvs
}
