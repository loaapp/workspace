package engine_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/internal/testenv"
)

// preparedFixture is a workspace actor under strategy whose policy exposes
// secrets to its commands by the variables in refs (each a reference to the
// secret of the same name in lower case) and sets NODE_ENV as a literal.
func preparedFixture(t *testing.T, actor, strategy string, secrets secretsMap, refs ...string) *engine.Engine {
	t.Helper()
	f := newShellFixture(t, secrets, hosts{})
	f.Policy.Env = map[string]string{"NODE_ENV": "development"}
	for _, n := range refs {
		f.Policy.Env[n] = "secret:" + strings.ToLower(n)
	}
	openShell(t, f, actor, strategy)
	return f.eng(t, actor)
}

// environOf runs cmd and answers the environment it printed (/usr/bin/env),
// and the whole of what it printed.
func environOf(t *testing.T, cmd *exec.Cmd) (map[string]string, string) {
	t.Helper()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	require.NoError(t, cmd.Run(), out.String())
	env := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		k, v, _ := strings.Cut(line, "=")
		env[k] = v
	}
	return env, out.String()
}

func namesOf(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for k := range env {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// A bare command is built as Command builds it, under the same confinement,
// with the same fixed variables, the policy's literals and the proxy's
// variables, and with none of the policy's exposed secrets: the variable
// that names one is not set, and its value is nowhere in the command's
// environment. Under every strategy the machine has.
func TestABareCommandCarriesNoneOfThePolicysSecrets(t *testing.T) {
	for i, strategy := range strategies(t) {
		t.Run(strategy, func(t *testing.T) {
			e := preparedFixture(t, fmt.Sprintf("p.b%d", i), strategy, secretsMap{"npm_token": fakeSecret}, "NPM_TOKEN")
			pr, err := e.Prepare(context.Background(), nil)
			require.NoError(t, err)
			defer pr.Close()

			full := pr.Command([]string{"/usr/bin/env"}, "")
			bare := pr.CommandBare([]string{"/usr/bin/env"}, "")
			assert.Equal(t, full.Path, bare.Path, "the same confinement")
			assert.Equal(t, full.Args, bare.Args)
			assert.Equal(t, full.Dir, bare.Dir)
			assert.Equal(t, full.SysProcAttr, bare.SysProcAttr)
			for _, kv := range bare.Env {
				assert.False(t, strings.Contains(kv, fakeSecret), "the bare command's environment holds the value, in %s", strings.SplitN(kv, "=", 2)[0])
			}

			withSecrets, _ := environOf(t, full)
			assert.Equal(t, fakeSecret, withSecrets["NPM_TOKEN"], "Command carries the exposed secret, as before")
			assert.Equal(t, "development", withSecrets["NODE_ENV"])

			got, printed := environOf(t, bare)
			assert.NotContains(t, printed, fakeSecret)
			assert.NotContains(t, got, "NPM_TOKEN")
			want := []string{"ALL_PROXY", "CI", "GIT_PAGER", "GIT_TERMINAL_PROMPT", "HOME", "HTTPS_PROXY", "HTTP_PROXY", "LANG", "LESS", engine.MarkVar, "NODE_ENV",
				"NO_COLOR", "NO_PROXY", "PAGER", "PATH", "PIP_PROGRESS_BAR", "TERM", "TMPDIR", "TQDM_DISABLE", "all_proxy", "http_proxy", "https_proxy", "no_proxy"}
			if strategy == sandbox.Bubblewrap {
				// bubblewrap sets PWD where it changes into the command's
				// directory; Seatbelt and none set nothing
				want = append(want, "PWD")
				sort.Strings(want)
				assert.Equal(t, bare.Dir, got["PWD"], "PWD is the command's directory")
			}
			assert.Equal(t, want, namesOf(got), "the bare environment, whole")
			assert.Regexp(t, `^[0-9a-f]{16}\.[0-9]+$`, got[engine.MarkVar], "the marker: the workspace's part, a dot, the command's number")
			delete(withSecrets, "NPM_TOKEN")
			assert.Equal(t, withSecrets, got, "everything else as Command has it")
		})
	}
}

// fakeA and fakeB overlap (the end of one is the start of the other), and
// fakeTiny is under four characters, which is never redacted. All are
// obvious fakes.
const (
	fakeLong = "fake-long-value-0001"
	fakeA    = "xxfake-ab"
	fakeB    = "fake-abcd-yy"
	fakeTiny = "abc"
)

func redactorSecrets() secretsMap {
	return secretsMap{"long_token": fakeLong, "a_token": fakeA, "b_token": fakeB, "tiny": fakeTiny}
}

// closeCounter is a writer that counts the times it was closed.
type closeCounter struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	closed int
}

func (c *closeCounter) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *closeCounter) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed++
	return nil
}

func (c *closeCounter) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

// A preparation's redactor redacts a stream of the workspace's exposed
// values as the engine's own commands' output is: a value split across two
// writes, values that overlap, each by its variable's label; a value under
// four characters is let through. What may begin a value is held back, and
// Close writes it, judged as the end of the stream, lets go of the
// redactor's values, and leaves the writer under it open.
func TestAPreparationsRedactorRedactsAStreamOfItsValues(t *testing.T) {
	e := preparedFixture(t, "p.r", sandbox.None, redactorSecrets(), "LONG_TOKEN", "A_TOKEN", "B_TOKEN", "TINY")
	pr, err := e.Prepare(context.Background(), nil)
	require.NoError(t, err)
	defer pr.Close()

	var w closeCounter
	r, err := pr.Redactor(&w)
	require.NoError(t, err)
	assert.True(t, engine.RedactorHolds(r, fakeLong))
	for _, chunk := range []string{"a fake-long-", "value-0001 b\n", "1 xxfake-abcd-yy 2\n", "abc stays\n", "tail fake-lo"} {
		n, err := r.Write([]byte(chunk))
		require.NoError(t, err)
		assert.Equal(t, len(chunk), n)
	}
	assert.Equal(t, "a [LONG_TOKEN] b\n1 [A_TOKEN][B_TOKEN] 2\nabc stays\ntail ", w.String(), "what may begin a value is held back")
	require.NoError(t, r.Close())
	assert.Equal(t, "a [LONG_TOKEN] b\n1 [A_TOKEN][B_TOKEN] 2\nabc stays\ntail fake-lo", w.String(), "Close writes what was held back")
	assert.Zero(t, w.closed, "the writer under it is left open")
	for _, v := range []string{fakeLong, fakeA, fakeB} {
		assert.False(t, engine.RedactorHolds(r, v), "after Close the redactor holds no value")
	}

	_, err = r.Write([]byte(fakeLong))
	assert.Error(t, err, "a closed redactor takes nothing")
	assert.NotContains(t, w.String(), fakeLong)
	assert.NoError(t, r.Close(), "a second Close does nothing")
}

// Each redactor holds a copy of the values of its own, until its Close: one
// asked for before the preparation's Close outlives it, and the
// preparation's own copy goes at its Close. Command and Redactor may be
// asked for in either order, each more than once.
func TestEachRedactorHoldsItsOwnCopyUntilItsClose(t *testing.T) {
	e := preparedFixture(t, "p.l", sandbox.None, redactorSecrets(), "LONG_TOKEN")
	pr, err := e.Prepare(context.Background(), nil)
	require.NoError(t, err)
	assert.True(t, engine.PreparedHolds(pr, fakeLong), "a preparation holds the values from Prepare")

	var w1, w2 closeCounter
	r1, err := pr.Redactor(&w1)
	require.NoError(t, err)
	cmd := pr.Command([]string{"/usr/bin/true"}, "")
	r2, err := pr.Redactor(&w2)
	require.NoError(t, err)
	_ = pr.CommandBare([]string{"/usr/bin/true"}, "")
	require.NoError(t, r1.Close())
	assert.False(t, engine.RedactorHolds(r1, fakeLong))
	assert.True(t, engine.RedactorHolds(r2, fakeLong), "one redactor's Close does not touch another's copy")
	assert.True(t, engine.PreparedHolds(pr, fakeLong))

	require.NoError(t, pr.Close())
	assert.False(t, engine.PreparedHolds(pr, fakeLong), "the preparation lets go of its own at its Close")
	assert.True(t, engine.RedactorHolds(r2, fakeLong), "a redactor asked for before the preparation's Close keeps its copy")
	_, err = r2.Write([]byte("late " + fakeLong + "\n"))
	require.NoError(t, err)
	require.NoError(t, r2.Close())
	assert.Equal(t, "late [LONG_TOKEN]\n", w2.String())
	assert.Contains(t, strings.Join(cmd.Env, "\n"), fakeLong, "the exec.Cmd's environment is the embedder's to let go of")

	// asked for too late, a redactor is refused: there is nothing left to
	// redact with, and a writer that let the bytes through would leak them
	var late closeCounter
	r3, err := pr.Redactor(&late)
	require.Error(t, err)
	assert.Equal(t, engine.CodeValuesDropped, fault.As(err).Code)
	assert.Nil(t, r3)
}

// A redactor of a preparation that exposes no secret writes on what it is
// given.
func TestARedactorWithoutValuesWritesOnWhatItIsGiven(t *testing.T) {
	e := preparedFixture(t, "p.n", sandbox.None, nil)
	pr, err := e.Prepare(context.Background(), nil)
	require.NoError(t, err)
	defer pr.Close()
	var w closeCounter
	r, err := pr.Redactor(&w)
	require.NoError(t, err)
	_, err = r.Write([]byte("plain fake-lo"))
	require.NoError(t, err)
	assert.Equal(t, "plain fake-lo", w.String())
	require.NoError(t, r.Close())
}

// Writes from several goroutines at once are safe: each is taken whole, so
// a value whole in one write is redacted wherever the writes interleave.
func TestARedactorTakesWritesFromSeveralGoroutines(t *testing.T) {
	e := preparedFixture(t, "p.c", sandbox.None, redactorSecrets(), "LONG_TOKEN")
	pr, err := e.Prepare(context.Background(), nil)
	require.NoError(t, err)
	defer pr.Close()
	var w closeCounter
	r, err := pr.Redactor(&w)
	require.NoError(t, err)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				_, _ = r.Write([]byte("line " + fakeLong + "\n"))
			}
		}()
	}
	wg.Wait()
	require.NoError(t, r.Close())
	assert.False(t, strings.Contains(w.String(), fakeLong), "a value is let through")
	assert.Equal(t, 400, strings.Count(w.String(), "line [LONG_TOKEN]\n"))
}

// held is a command started with its stdin a pipe the test holds and its
// stdout read line by line: it prints "up", then waits on the pipe, so that
// the test acts while it runs and releases it when it is done, without
// sleeping.
type held struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	lines *bufio.Scanner
}

func startHeld(t *testing.T, cmd *exec.Cmd) *held {
	t.Helper()
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	cmd.Stderr = cmd.Stdout
	require.NoError(t, cmd.Start())
	h := &held{cmd: cmd, stdin: stdin, lines: bufio.NewScanner(stdout)}
	require.True(t, h.lines.Scan(), "the command printed nothing")
	require.Equal(t, "up", h.lines.Text())
	return h
}

// release lets the command go on, and answers the rest of what it printed
// and its exit code once it has ended.
func (h *held) release(t *testing.T) (string, int) {
	t.Helper()
	_, err := h.stdin.Write([]byte("go\n"))
	require.NoError(t, err)
	require.NoError(t, h.stdin.Close())
	var rest []string
	for h.lines.Scan() {
		rest = append(rest, h.lines.Text())
	}
	err = h.cmd.Wait()
	if ee, ok := err.(*exec.ExitError); ok {
		return strings.Join(rest, "\n"), ee.ExitCode()
	}
	require.NoError(t, err)
	return strings.Join(rest, "\n"), 0
}

// DropSecrets lets go of the preparation's values and of nothing else: a
// command built before it runs on to its end, CommandBare still builds,
// Command builds the bare environment, and a redactor is refused. Twice, and
// after Close, it does nothing. Under every strategy the machine has.
func TestDropSecretsLetsGoOfTheValuesAndNothingElse(t *testing.T) {
	for i, strategy := range strategies(t) {
		t.Run(strategy, func(t *testing.T) {
			e := preparedFixture(t, fmt.Sprintf("p.d%d", i), strategy, secretsMap{"npm_token": fakeSecret}, "NPM_TOKEN")
			pr, err := e.Prepare(context.Background(), nil)
			require.NoError(t, err)
			before := startHeld(t, pr.Command([]string{"/bin/sh", "-c", `echo up; read x; [ -n "$NPM_TOKEN" ] && echo had-it; echo done`}, ""))

			pr.DropSecrets()
			assert.False(t, engine.PreparedHolds(pr, fakeSecret), "the preparation holds no value")
			_, err = pr.Redactor(io.Discard)
			require.Error(t, err)
			assert.Equal(t, engine.CodeValuesDropped, fault.As(err).Code)

			cmd := pr.Command([]string{"/usr/bin/env"}, "")
			for _, kv := range cmd.Env {
				assert.False(t, strings.Contains(kv, fakeSecret), "Command's environment holds the value, in %s", strings.SplitN(kv, "=", 2)[0])
			}
			got, printed := environOf(t, cmd)
			assert.NotContains(t, printed, fakeSecret)
			assert.NotContains(t, got, "NPM_TOKEN", "Command builds the bare environment")
			bare, _ := environOf(t, pr.CommandBare([]string{"/usr/bin/env"}, ""))
			assert.Equal(t, bare, got)
			assert.Equal(t, "development", bare["NODE_ENV"])

			out, code := before.release(t)
			assert.Equal(t, 0, code, out)
			assert.Equal(t, "had-it\ndone", out, "a command built before the drop keeps its environment and runs to its end")

			pr.DropSecrets()
			assert.False(t, engine.PreparedHolds(pr, fakeSecret))
			require.NoError(t, pr.Close())
			pr.DropSecrets()
			assert.False(t, engine.PreparedHolds(pr, fakeSecret))
		})
	}
}

// Close lets go of the values and removes the directory the command's ports
// are published into; a command built from the preparation and still
// running keeps its proxy and its temporary directory, and runs to its end.
// Under every strategy the machine has.
func TestARunningCommandOutlivesItsPreparationsClose(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		testenv.Skip(t, "curl is not on this machine's PATH: the test drives it through the proxy")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "registry says hi") }))
	defer srv.Close()
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	for i, strategy := range strategies(t) {
		t.Run(strategy, func(t *testing.T) {
			f := newShellFixture(t, nil, hosts{"registry.allowed.test": "127.0.0.1"})
			f.Policy.Allow = []string{"registry.allowed.test"}
			actor := fmt.Sprintf("p.k%d", i)
			openShell(t, f, actor, strategy)
			pr, err := f.eng(t, actor).Prepare(context.Background(), nil)
			require.NoError(t, err)
			ports := engine.PreparedPorts(pr)
			require.NotEmpty(t, ports)
			h := startHeld(t, pr.CommandBare([]string{"/bin/sh", "-c", `echo up; read x; touch "$TMPDIR/after" && echo temp-ok; ` +
				`/usr/bin/curl -sS --max-time 10 http://registry.allowed.test:` + port + `/; echo; echo done`}, ""))

			require.NoError(t, pr.Close())
			_, err = os.Stat(ports)
			assert.True(t, os.IsNotExist(err), "Close removes the ports directory")
			exists(t, pr.Temp())

			out, code := h.release(t)
			assert.Equal(t, 0, code, out)
			assert.Equal(t, "temp-ok\nregistry says hi\ndone", out, "the command keeps its temporary directory and its proxy, and ends normally")
			exists(t, filepath.Join(pr.Temp(), "tmp", "after"))
		})
	}
}
