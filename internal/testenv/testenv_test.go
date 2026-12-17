package testenv

import (
	"strings"
	"testing"
)

// recorder stands in for a test, to see what Skip does to one.
type recorder struct {
	testing.TB
	skipped, failed string
}

func (r *recorder) Helper()                      {}
func (r *recorder) Skip(args ...any)             { r.skipped = args[0].(string) }
func (r *recorder) Fatalf(f string, args ...any) { r.failed = f + " " + args[len(args)-1].(string) }

func TestSkipSkipsUnlessNoSkipIsSet(t *testing.T) {
	t.Setenv(NoSkip, "")
	r := &recorder{}
	Skip(r, "%s is not on this machine", "bwrap")
	if r.skipped != "bwrap is not on this machine" || r.failed != "" {
		t.Errorf("skipped %q, failed %q", r.skipped, r.failed)
	}

	t.Setenv(NoSkip, "1")
	r = &recorder{}
	Skip(r, "%s is not on this machine", "bwrap")
	if r.skipped != "" || !strings.Contains(r.failed, "bwrap is not on this machine") {
		t.Errorf("skipped %q, failed %q", r.skipped, r.failed)
	}
}
