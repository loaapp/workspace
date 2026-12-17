package engine_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/gitws"
)

// versionSays is the machine's git with its version said as version.
type versionSays struct {
	next    gitws.Runner
	version string
}

func (r versionSays) Run(ctx context.Context, c gitws.Cmd) (gitws.Result, error) {
	if len(c.Args) > 0 && c.Args[len(c.Args)-1] == "--version" {
		return gitws.Result{Stdout: []byte(r.version)}, nil
	}
	return r.next.Run(ctx, c)
}

// An engine that starts over a git outside the versions the snapshot's
// retry was tried on says so in its log, once, at warning level: the
// version found, the versions tried and what it means. A second engine
// over the same git says nothing more; a git inside them is not said; a
// git whose version cannot be read is said the same way. Nothing else
// changes: the engine starts.
func TestAnEngineSaysAGitOutsideTheVersionsTriedOnce(t *testing.T) {
	for _, c := range []struct {
		version, said string
	}{
		{"git version 2.40.1\n", "engine: git 2.40.1 is outside the versions the snapshot's retry was tried on (2.43.0 to 2.56.0): it may word a file that changed while it read the tree otherwise, and a snapshot taken while files change may then fail where it would have been tried again; nothing else changes"},
		{"git version 2.60.0\n", "engine: git 2.60.0 is outside the versions the snapshot's retry was tried on (2.43.0 to 2.56.0)"},
		{"something else\n", "engine: git's version could not be read, so it may be outside the versions the snapshot's retry was tried on (2.43.0 to 2.56.0)"},
		{"git version 2.50.1\n", ""},
	} {
		t.Run(strings.TrimSpace(c.version), func(t *testing.T) {
			f := enginetest.NewFixture(t)
			log := &logBuffer{}
			f.Config.Logger = slog.New(slog.NewTextHandler(log, nil))
			g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: versionSays{next: gitws.Exec{Path: enginetest.GitBin(t)}, version: c.version}, Home: f.Home, Clock: f.Clock})
			require.NoError(t, err)
			f.Config.Git = g
			_, err = f.Open(t, "v.w1", enginetest.Open{})
			require.NoError(t, err, "the engine starts")
			_, err = f.Open(t, "v.w2", enginetest.Open{})
			require.NoError(t, err)
			if c.said == "" {
				assert.NotContains(t, log.String(), "versions the snapshot's retry was tried on")
				return
			}
			assert.Equal(t, 1, strings.Count(log.String(), "versions the snapshot's retry was tried on"), "said once: %s", log.String())
			assert.Contains(t, log.String(), "level=WARN")
			assert.Contains(t, log.String(), c.said)
		})
	}
}
