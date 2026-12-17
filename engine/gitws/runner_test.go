package gitws_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/gitws"
)

// The pipe a credential travels by, tried with a shell in git's place: what
// a program git started could do with the two descriptors it inherits.

func shell(t *testing.T, ctx context.Context, script string, ask func() []byte) gitws.Result {
	t.Helper()
	res, err := gitws.Exec{Path: "/bin/sh"}.Run(ctx, gitws.Cmd{Dir: t.TempDir(), Args: []string{"-c", script}, Env: []string{"PATH=/usr/bin:/bin"}, Ask: ask})
	require.NoError(t, err)
	return res
}

func TestTheCredentialIsInThePipeOnlyWhenAskedFor(t *testing.T) {
	ctx := context.Background()
	asked := 0
	ask := func() []byte { asked++; return []byte("password=made-up\n") }

	// asked for as the helper asks: answered
	res := shell(t, ctx, `echo get >&4; cat <&3`, ask)
	assert.Equal(t, "password=made-up\n", string(res.Stdout))
	assert.Equal(t, 1, asked)

	// asked for twice: answered once
	asked = 0
	res = shell(t, ctx, `echo get >&4; cat <&3; echo get >&4; cat <&3; echo end`, ask)
	assert.Equal(t, "password=made-up\nend\n", string(res.Stdout))
	assert.Equal(t, 1, asked)

	// never asked for: the credential is never read, and nothing was in
	// the pipe for whoever closes its asking end and reads
	asked = 0
	res = shell(t, ctx, `exec 4>&-; cat <&3; echo end`, ask)
	assert.Equal(t, "end\n", string(res.Stdout))
	assert.Zero(t, asked)

	// something other than the asking: not answered
	res = shell(t, ctx, `echo store >&4; cat <&3; echo end`, ask)
	assert.Equal(t, "end\n", string(res.Stdout))
	assert.Zero(t, asked)

	// a run with no asking has no such descriptors at all
	res = shell(t, ctx, `{ echo get >&4; } 2>/dev/null || echo closed`, nil)
	assert.Equal(t, "closed\n", string(res.Stdout))
}

// A program that reads the pipe without asking waits for nothing longer
// than the run's own context.
func TestAReaderThatNeverAsksEndsWithTheRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = gitws.Exec{Path: "/bin/sh"}.Run(ctx, gitws.Cmd{Dir: t.TempDir(), Args: []string{"-c", `cat <&3`}, Env: []string{"PATH=/usr/bin:/bin"},
			Ask: func() []byte { return []byte("password=made-up\n") }})
	}()
	cancel()
	<-done
}
