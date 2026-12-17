// The workspace binary. Everything but what only main may do lives in package
// cli.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/loaapp/workspace/cli"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/reaper"
)

// Stamped at build with -ldflags.
var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

func main() {
	// Inside a confinement this binary is the confinement's helper, and
	// nothing else of it runs.
	if len(os.Args) > 1 && os.Args[1] == sandbox.HelperArg {
		os.Exit(sandbox.HelperMain(os.Args[2:]))
	}
	// As its machine's first process, in a container, this binary is a small
	// init over a copy of itself, which does the rest: it reaps what the
	// workspace's commands leave behind, which the engine cannot.
	if code, ok := reaper.Main(os.Stderr); ok {
		os.Exit(code)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	deps := cli.Deps{
		NewID:   newID,
		Version: version,
		Commit:  commit,
		Date:    date,
		Clock:   clock{},
		Random:  func(b []byte) error { _, err := rand.Read(b); return err },
		GOOS:    runtime.GOOS,
	}
	if exe, err := os.Executable(); err == nil {
		deps.Helper = []string{exe, sandbox.HelperArg}
	}
	os.Exit(cli.Main(ctx, os.Args[1:], os.Stdout, os.Stderr, deps))
}

// clock is the machine's clock.
type clock struct{}

func (clock) Now() time.Time { return time.Now() }

func newID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // the system's randomness is gone; nothing sensible follows
	}
	return hex.EncodeToString(b[:])
}
