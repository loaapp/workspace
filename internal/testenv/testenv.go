// Package testenv is where a test of this repository skips. A test skips
// when the machine lacks something it needs (bubblewrap, python3, curl), and
// on a developer's machine that is right. On the machine whose job is to run
// every test it is not: there a skipped test is an untested engine, and the
// confinement of commands is tested nowhere else on Linux. So continuous
// integration sets NoSkip, and a skip there is a failure that says what the
// machine lacks.
package testenv

import (
	"fmt"
	"os"
	"testing"
)

// NoSkip is the environment variable that turns every skip into a failure.
const NoSkip = "WORKSPACE_TEST_NO_SKIP"

// Skip skips the test, saying why, unless NoSkip is set, in which case the
// test fails with the same reason.
func Skip(t testing.TB, format string, args ...any) {
	t.Helper()
	why := fmt.Sprintf(format, args...)
	if os.Getenv(NoSkip) != "" {
		t.Fatalf("%s is set, so this test may not skip, and it would have: %s", NoSkip, why)
		return
	}
	t.Skip(why)
}
