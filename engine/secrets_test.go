package engine_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/sandbox"
)

// fakeSecret is the value of the secret these tests expose to a command: an
// obvious fake, which is all a failing assertion may print.
const fakeSecret = "tok-fake-secret-value"

// secretFixture is a workspace p.bg whose policy exposes fakeSecret to its
// commands as NPM_TOKEN, run unconfined.
func secretFixture(t *testing.T) (*procFixture, *engine.Engine) {
	t.Helper()
	f := newProcFixture(t)
	f.secrets = secretsMap{"npm": fakeSecret}
	f.Config.IsSecretRef, f.Config.Secrets = isSecretRef, f.secrets.resolve
	f.Policy.Env = map[string]string{"NPM_TOKEN": "secret:npm"}
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	return f, f.eng(t, "p.bg")
}

// A secret's value lives as long as its use (docs/design.md §6): a
// background process holds it while it runs, so that what it prints is
// redacted, and lets go of it once it has ended and its output is kept.
func TestASecretsValueIsDroppedOnceItsProcessHasEnded(t *testing.T) {
	f, e := secretFixture(t)
	row, _, err := e.Start(context.Background(), engine.Call{}, engine.Command{
		Command: "echo first $NPM_TOKEN; while [ ! -e go ]; do sleep 0.05; done; echo last $NPM_TOKEN",
	})
	require.NoError(t, err)
	until(t, e, row.ID, engine.Condition{Until: engine.UntilOutput, Pattern: "^first"})
	assert.Equal(t, []string{"values"}, engine.HeldBy(e, row.ID, fakeSecret),
		"while it runs, the process holds the value to redact its output of, and nothing else holds it")

	require.NoError(t, os.WriteFile(filepath.Join(f.Space("p.bg").Root, "go"), nil, 0o644))
	until(t, e, row.ID, engine.Condition{Until: engine.UntilExit})
	assert.Empty(t, engine.HeldBy(e, row.ID, fakeSecret), "once it has ended, nothing of the engine's holds the value")
	assert.Equal(t, "first [NPM_TOKEN]\nlast [NPM_TOKEN]\n", outputOf(t, e, row.ID))
}

// What a command prints is redacted as it is taken in, before the capture,
// the output's file on disk or a watch sees it: a value printed in the last
// write before the command exits, and one split across two writes, are
// redacted too, and stay redacted once the values are dropped.
func TestOutputIsRedactedAsItIsTakenIn(t *testing.T) {
	f, e := secretFixture(t)
	root := f.Space("p.bg").Root
	row, _, err := e.Start(context.Background(), engine.Call{}, engine.Command{
		Command: `echo first $NPM_TOKEN; printf 'split %s' "${NPM_TOKEN:0:8}"; touch half; while [ ! -e go ]; do sleep 0.05; done; ` +
			`printf '%s end\n' "${NPM_TOKEN:8}"; printf 'last %s' "$NPM_TOKEN"`,
		Watches: []engine.WatchSpec{{Name: "first", Pattern: "^first"}, {Name: "split", Pattern: "^split"}},
	})
	require.NoError(t, err)
	first := until(t, e, row.ID, engine.Condition{Until: engine.UntilOutput, Name: "first"})
	assert.Equal(t, "first [NPM_TOKEN]", first.Line)
	exists(t, filepath.Join(root, "half"))
	assert.Equal(t, []string{"values"}, engine.HeldBy(e, row.ID, fakeSecret),
		"neither the capture nor the output's file on disk holds the value raw")

	require.NoError(t, os.WriteFile(filepath.Join(root, "go"), nil, 0o644))
	until(t, e, row.ID, engine.Condition{Until: engine.UntilExit})
	assert.Empty(t, engine.HeldBy(e, row.ID, fakeSecret))
	want := "first [NPM_TOKEN]\nsplit [NPM_TOKEN] end\nlast [NPM_TOKEN]"
	assert.Equal(t, want, outputOf(t, e, row.ID))
	split, err := e.Await(context.Background(), row.ID, engine.Condition{Until: engine.UntilOutput, Name: "split"})
	require.NoError(t, err)
	assert.Equal(t, "split [NPM_TOKEN] end", split.Line)
	assert.Equal(t, int64(strings.Index(want, "split")), split.Offset)
	kept, _, err := f.Space("p.bg").State.ReadOutput(context.Background(), row.ID, 0, 1<<20)
	require.NoError(t, err)
	assert.Equal(t, want, string(kept), "the state keeps the output redacted")
}

// Once an ended process's values are dropped, the process operation still
// answers its output and what it printed redacted: nothing redacts on the
// way out.
func TestAnEndedProcessIsReadRedactedAfterItsValuesAreDropped(t *testing.T) {
	f, e := secretFixture(t)
	id, _ := f.start(t, "echo first $NPM_TOKEN; echo second $NPM_TOKEN")
	f.event(t, engine.EventExited, id)
	assert.Empty(t, engine.HeldBy(e, id, fakeSecret))

	out := f.call(t, "p.bg", "process", map[string]any{"action": "output", "id": id})
	require.Nil(t, out.Error, "%+v", out.Error)
	assert.Contains(t, out.text(t), "2: second [NPM_TOKEN]")
	printed := f.wait(t, map[string]any{"id": id, "until": "output", "pattern": "^second"})
	require.Nil(t, printed.Error, "%+v", printed.Error)
	assert.Equal(t, "second [NPM_TOKEN]", printed.str(t, "line"))
	exited := f.wait(t, map[string]any{"id": id, "until": "exit"})
	require.Nil(t, exited.Error, "%+v", exited.Error)
	for _, r := range []reply{out, printed, exited} {
		raw, _ := json.Marshal(r)
		assert.NotContains(t, string(raw), fakeSecret)
	}
}

// A foreground command's values live until its call answers: after it,
// nothing of the engine's holds them.
func TestNothingOfAForegroundCommandsSecretIsKept(t *testing.T) {
	f, e := secretFixture(t)
	r := f.call(t, "p.bg", "shell", map[string]any{"command": "echo $NPM_TOKEN; printf 'last %s' $NPM_TOKEN"})
	require.Nil(t, r.Error, "%+v", r.Error)
	assert.Equal(t, "[NPM_TOKEN]\nlast [NPM_TOKEN]", r.str(t, "output"))
	assert.Zero(t, engine.Redacting(e), "no command's output is being redacted, so no values are held for one")
	rows, err := e.ProcessRows(context.Background())
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// A change's check is a process too: it lets go of its values when it has
// ended, and its output is kept redacted.
func TestACheckDropsItsSecretsValueWhenItHasEnded(t *testing.T) {
	sp, _ := checkFixture(t, func(f *enginetest.Fixture) {
		f.Config.IsSecretRef = isSecretRef
		f.Config.Secrets = secretsMap{"npm": fakeSecret}.resolve
		f.Policy.Env = map[string]string{"NPM_TOKEN": "secret:npm"}
	})
	e := sp.Engine
	tr, err := e.Files()
	require.NoError(t, err)
	c := checkOf(t, e, "echo checked $NPM_TOKEN; true")
	_, err = tr.Write(context.Background(), files.WriteArgs{Path: "calc.go", Content: strings.Replace(enginetest.CalcGo, "a - b", "a + b", 1),
		Shown: files.Hash([]byte(enginetest.CalcGo)), Check: c})
	require.NoError(t, err)
	row, ran := c.Process()
	require.True(t, ran)
	assert.Empty(t, engine.HeldBy(e, row.ID, fakeSecret))
	assert.Equal(t, "checked [NPM_TOKEN]\n", outputOf(t, e, row.ID))
	c.Close()
	assert.Zero(t, engine.Redacting(e))
}

// Close ends every process, and each lets go of its values once it has
// ended.
func TestCloseDropsTheValuesOfEveryProcess(t *testing.T) {
	_, e := secretFixture(t)
	var ids []string
	for range 2 {
		row, _, err := e.Start(context.Background(), engine.Call{}, engine.Command{Command: "echo up $NPM_TOKEN; sleep 60"})
		require.NoError(t, err)
		until(t, e, row.ID, engine.Condition{Until: engine.UntilOutput, Pattern: "^up"})
		ids = append(ids, row.ID)
	}
	require.NoError(t, e.Close(context.Background(), "the test is done with it"))
	for _, id := range ids {
		assert.Empty(t, engine.HeldBy(e, id, fakeSecret), "process %s", id)
	}
	assert.Zero(t, engine.Redacting(e))
}

// A watch, and a wait for output with a pattern, are matched against the
// output as it is kept, redacted as it was taken in: a pattern that is the
// value itself never matches, and one for the text that stands for it does.
func TestAWatchIsMatchedAgainstTheRedactedOutput(t *testing.T) {
	f, e := secretFixture(t)
	row, _, err := e.Start(context.Background(), engine.Call{}, engine.Command{
		Command: "echo got $NPM_TOKEN",
		Watches: []engine.WatchSpec{{Name: "value", Pattern: fakeSecret}, {Name: "label", Pattern: `^got \[NPM_TOKEN\]$`}},
	})
	require.NoError(t, err)
	until(t, e, row.ID, engine.Condition{Until: engine.UntilExit})

	label := f.wait(t, map[string]any{"id": row.ID, "until": "output", "name": "label"})
	require.Nil(t, label.Error, "%+v", label.Error)
	assert.Equal(t, "got [NPM_TOKEN]", label.str(t, "line"))
	byLabel := f.wait(t, map[string]any{"id": row.ID, "until": "output", "pattern": `\[NPM_TOKEN\]`})
	require.Nil(t, byLabel.Error, "%+v", byLabel.Error)
	assert.Equal(t, "got [NPM_TOKEN]", byLabel.str(t, "line"))

	for _, args := range []map[string]any{
		{"id": row.ID, "until": "output", "name": "value"},
		{"id": row.ID, "until": "output", "pattern": fakeSecret},
	} {
		r := f.wait(t, args)
		raw, _ := json.Marshal(r)
		assert.NotContains(t, string(raw), fakeSecret, "%v", args)
		assert.NotContains(t, r.Result, "line", "the value's pattern matched a line: %v", args)
		assert.Contains(t, r.text(t), "before it was printing a match")
	}
}
