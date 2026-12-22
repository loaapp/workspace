package engine_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/fault"
)

// A policy is a plain value: an embedder keeps it as JSON and is handed it
// back unchanged, and reading it needs no engine.
func TestAPolicyIsAPlainValueKeptAsJSON(t *testing.T) {
	p := engine.Policy{Push: engine.PushNone, Auth: "secret:gh", DenyRead: []string{"secrets/**"}, Check: map[string]string{"go": "go vet"},
		Sandbox: "auto", Env: map[string]string{"NODE_ENV": "development", "NPM_TOKEN": "secret:npm"}, Allow: []string{"registry.npmjs.org"},
		Shell:   &engine.Shell{Timeout: engine.Duration(30 * time.Second), MaxTimeout: engine.Duration(time.Minute), OutputChars: 2000, OnTimeout: engine.OnTimeoutKill},
		Approve: []string{"terraform apply"}}
	require.NoError(t, p.Validate())
	raw, err := json.Marshal(p)
	require.NoError(t, err)
	back, err := engine.ParsePolicy(raw)
	require.NoError(t, err)
	assert.Equal(t, p, back)
	again, err := json.Marshal(back)
	require.NoError(t, err)
	assert.JSONEq(t, string(raw), string(again), "handed back unchanged")

	for _, empty := range []string{"", "null", "{}", "  "} {
		got, err := engine.ParsePolicy(json.RawMessage(empty))
		require.NoError(t, err, "%q", empty)
		assert.Equal(t, engine.Policy{}, got, "%q is the zero policy", empty)
	}
	require.NoError(t, engine.Policy{}.Validate(), "the zero policy is valid")
	assert.Equal(t, engine.PushBranch, engine.Policy{}.PushOf(), "push is the branch unless the policy says none")
}

// The validation is strict: an unknown setting is an error and never
// ignored, a value that is not one of its kind is an error and never a
// default, and settings that contradict each other are an error. Each fault
// names its setting, and all of them are reported at once.
func TestAPolicyIsValidatedStrictly(t *testing.T) {
	for name, c := range map[string]struct {
		raw   string
		field string
	}{
		"an unknown setting":                 {`{"sandbx":"none"}`, ""},
		"an unknown setting of the shell":    {`{"shell":{"time_out":"5s"}}`, ""},
		"a setting of the wrong type":        {`{"allow":"registry.npmjs.org"}`, ""},
		"something after the policy":         {`{} {}`, ""},
		"a push that is neither":             {`{"push":"force"}`, "push"},
		"a sandbox that is no strategy":      {`{"sandbox":"chroot"}`, "sandbox"},
		"a variable the engine sets":         {`{"env":{"HOME":"/root"}}`, "env.HOME"},
		"a variable's name that is no name":  {`{"env":{"1X":"v"}}`, "env.1X"},
		"an empty pattern to hide":           {`{"deny_read":["a/**",""]}`, "deny_read[1]"},
		"a pattern with a quote":             {`{"deny_read":["a/**","x\" y"]}`, "deny_read[1]"},
		"a pattern with a newline":           {`{"deny_read":["a\nb"]}`, "deny_read[0]"},
		"an empty host":                      {`{"allow":[" "]}`, "allow[0]"},
		"an empty pattern to hold":           {`{"approve":[""]}`, "approve[0]"},
		"a check with no command":            {`{"check":{"go":""}}`, "check.go"},
		"a negative timeout":                 {`{"shell":{"timeout":-1000}}`, "shell.timeout"},
		"a default timeout past the longest": {`{"shell":{"timeout":"10m","max_timeout":"1m"}}`, "shell.timeout"},
		"a negative count of characters":     {`{"shell":{"output_chars":-1}}`, "shell.output_chars"},
		"an on_timeout that is neither":      {`{"shell":{"on_timeout":"ignore"}}`, "shell.on_timeout"},
		"a duration that does not read":      {`{"shell":{"timeout":"soon"}}`, ""},
	} {
		_, err := engine.ParsePolicy(json.RawMessage(c.raw))
		require.Error(t, err, name)
		assert.True(t, fault.HasCode(err, engine.CodePolicy), "%s: %v", name, err)
		if c.field != "" {
			var fields []string
			for _, d := range fault.As(err).Details {
				fields = append(fields, d.Field)
			}
			assert.Equal(t, []string{c.field}, fields, name)
			assert.Contains(t, err.Error(), c.field, name)
		}
	}

	_, err := engine.ParsePolicy(json.RawMessage(`{"push":"force","sandbox":"chroot","shell":{"on_timeout":"ignore"}}`))
	require.Error(t, err)
	assert.Len(t, fault.As(err).Details, 3, "every fault is reported, not the first")
}

// A policy that holds connections, a setting the engine no longer has, is
// refused like any unknown setting and never read with the setting dropped:
// a caller that asked for a credential to be attached would otherwise get
// a policy that attaches nothing, and no word of it. The refusal says what
// became of the setting and what to do.
func TestAPolicyWithConnectionsIsRefusedSayingItWasRemoved(t *testing.T) {
	for _, raw := range []string{
		`{"allow":["jira.internal"],"connections":{"jira.internal":"jira"}}`,
		`{"connections":{}}`,
		`{"connections":null}`,
	} {
		_, err := engine.ParsePolicy(json.RawMessage(raw))
		require.Error(t, err, raw)
		assert.True(t, fault.HasCode(err, engine.CodePolicy), "%s: %v", raw, err)
		f := fault.As(err)
		require.Len(t, f.Details, 1, raw)
		assert.Equal(t, "connections", f.Details[0].Field, raw)
		assert.Equal(t, "removed", f.Details[0].Code, raw)
		for _, says := range []string{"connections was removed", "no longer added to a request", "over HTTPS only", "remove the key"} {
			assert.Contains(t, err.Error(), says, raw)
		}
	}
}
