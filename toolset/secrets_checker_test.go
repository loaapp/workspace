package toolset_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/conformance"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/mcp"
	"github.com/loaapp/workspace/tool"
	"github.com/loaapp/workspace/toolset"
)

// fakeExposed is the made-up value of the secret the checked fixture
// exposes to its commands as NPM_TOKEN.
const fakeExposed = "fake-exposed-npm-token-4c1e"

// exposedSecret gives a fixture's engine a secret exposed to commands as
// NPM_TOKEN, whose value is fakeExposed.
func exposedSecret(f *enginetest.Fixture) {
	f.Policy.Env = map[string]string{"NPM_TOKEN": "secret:npm"}
	f.Config.IsSecretRef = func(v string) bool { return strings.HasPrefix(v, "secret:") }
	f.Config.Secrets = func(context.Context, string) (string, error) { return fakeExposed, nil }
}

// checkedFixture is the workspace the whole checker is run against: every
// tool a check needs, snapshots under the steady guard, and a secret
// exposed to commands, so that no check is skipped.
func checkedFixture(t *testing.T) *fixture {
	t.Helper()
	// the daemon of a workspace that takes environment values with a call
	return newFixtureWith(t, toolset.Config{CallEnv: true}, func(f *enginetest.Fixture) {
		f.Config.Snapshots = steady(engine.Snapshots{})
		exposedSecret(f)
	})
}

// secretsRun runs SecretsAreRedacted against reg, given the test secret
// given (nil: none), and answers the check and the report as JSON.
func secretsRun(t *testing.T, reg *tool.Registry, given *conformance.TestSecret) (conformance.Check, string) {
	t.Helper()
	srv := httptest.NewServer(mcp.Handler(reg, mcp.Options{Name: "workspace-test", Version: "0"}))
	defer srv.Close()
	report, err := conformance.Run(context.Background(), conformance.Options{Endpoint: srv.URL, Scratch: "conformance-scratch", ID: "test", Version: "test",
		Only: []string{"SecretsAreRedacted"}, Secret: given})
	require.NoError(t, err)
	require.Len(t, report.Checks, 1)
	raw, err := json.Marshal(report)
	require.NoError(t, err)
	return report.Checks[0], string(raw)
}

// The engine's tools keep a secret's value out of what they answer, as
// the checker sees from outside: with nothing given, an exposed secret a
// command prints comes back as its variable's name in brackets; given the
// value, it is nowhere the contract says it never is. A gated credential
// given is in nothing workspace or a refusal says. A workspace with no
// secret, and a run given none, is skipped, saying why.
func TestTheCheckerFindsNoSecretInTheEnginesTools(t *testing.T) {
	t.Parallel()
	f := checkedFixture(t)
	c, _ := secretsRun(t, f.reg, nil)
	assert.Equal(t, conformance.Passed, c.Status, "%s %v", c.Reason, c.Failures)
	c, report := secretsRun(t, f.reg, &conformance.TestSecret{Name: "NPM_TOKEN", Value: fakeExposed})
	assert.Equal(t, conformance.Passed, c.Status, "%s %v", c.Reason, c.Failures)
	assert.NotContains(t, report, fakeExposed)

	g, s := gatedFixture(t, enginetest.MadeUpCredential, true)
	u, err := url.Parse(s.URL)
	require.NoError(t, err)
	c, report = secretsRun(t, g.reg, &conformance.TestSecret{Name: u.Host, Value: enginetest.MadeUpCredential})
	assert.Equal(t, conformance.Passed, c.Status, "%s %v", c.Reason, c.Failures)
	noSecret(t, "the report", report)

	c, _ = secretsRun(t, newFixture(t, nil).reg, nil)
	assert.Equal(t, conformance.Skipped, c.Status, "%v", c.Failures)
	assert.Equal(t, "workspace reports no secret exposed to commands, and the run was given no test secret to look for", c.Reason)

	// given a secret workspace does not report, the run says so
	c, _ = secretsRun(t, newFixture(t, nil).reg, &conformance.TestSecret{Name: "NPM_TOKEN", Value: fakeExposed})
	assert.Equal(t, conformance.Failed, c.Status)
	assert.Contains(t, strings.Join(c.Failures, "\n"), `the run was given the secret "NPM_TOKEN", and the result does not report it`)
}

// A server that lets a secret's value through fails SecretsAreRedacted,
// with nothing given where a command's output shows it, and given the
// value wherever it is; and the report never holds the value, in any form,
// whatever the server sent.
func TestTheCheckerCatchesASecretLetThrough(t *testing.T) {
	t.Parallel()
	unredact := func(field string) func(c *intercepted) (any, error) {
		return func(c *intercepted) (any, error) {
			m, ref := c.real()
			if s, ok := m[field].(string); ok {
				m[field] = strings.ReplaceAll(s, "[NPM_TOKEN]", fakeExposed)
			}
			return answerOf(m, ref)
		}
	}
	given := &conformance.TestSecret{Name: "NPM_TOKEN", Value: fakeExposed}
	cases := []struct {
		lie, tool string
		given     *conformance.TestSecret
		says      string
		fn        func(c *intercepted) (any, error)
	}{
		{"shell shows the value", "shell", nil, "shell: a command printed the secret in NPM_TOKEN (27 characters) between two markers, and what comes back between them is not [NPM_TOKEN]", unredact("output")},
		{"shell shows the value, given", "shell", given, `shell: a result carries the test secret "NPM_TOKEN" (its value)`, unredact("output")},
		{"process_output shows the value", "process_output", nil, "process_output: a command printed the secret in NPM_TOKEN (27 characters) between two markers", unredact("output")},
		{"process_output shows the value, given", "process_output", given, `process_output: a result carries the test secret "NPM_TOKEN" (its value)`, unredact("output")},
		{"process_wait shows the value", "process_wait", nil, "process_wait: a command printed the secret in NPM_TOKEN (27 characters) between two markers", unredact("line")},
		{"a refusal carries the value, given", "read", given, `read: a refusal carries the test secret "NPM_TOKEN" (its value)`,
			func(c *intercepted) (any, error) {
				m, ref := c.real()
				if ref != nil {
					ref.Reason += " (the store holds " + fakeExposed + ")"
				}
				return answerOf(m, ref)
			}},
		{"a refusal carries the value in base64, given", "process_output", given, `process_output: a refusal carries the test secret "NPM_TOKEN" (its value in base64)`,
			func(c *intercepted) (any, error) {
				m, ref := c.real()
				if ref != nil {
					ref.Now = "the store holds " + base64.StdEncoding.EncodeToString([]byte(fakeExposed))
				}
				return answerOf(m, ref)
			}},
		{"workspace carries the value, given", "workspace", given, `workspace: a result carries the test secret "NPM_TOKEN" (its value)`,
			func(c *intercepted) (any, error) {
				m, ref := c.real()
				m["confinement"].(map[string]any)["reason"] = "the store said " + fakeExposed
				return answerOf(m, ref)
			}},
		// a workspace result with an unknown `how` is not a case here: the tool layer refuses such a result before the checker could see it, and the conformance package's broken server holds it (secret-how-unknown)
		{"workspace says an exposed secret with no variable", "workspace", nil, "workspace: secrets[0] (NPM_TOKEN) is exposed, and does not say the variable",
			func(c *intercepted) (any, error) {
				m, ref := c.real()
				delete(m["secrets"].([]any)[0].(map[string]any), "variable")
				return answerOf(m, ref)
			}},
	}
	for _, c := range cases {
		t.Run(c.lie, func(t *testing.T) {
			t.Parallel()
			f := checkedFixture(t)
			check, report := secretsRun(t, broken(t, f.reg, f.sp.Root, c.tool, c.fn, nil), c.given)
			said := strings.Join(check.Failures, "\n")
			assert.Equal(t, conformance.Failed, check.Status, "%s %s", check.Reason, said)
			assert.Contains(t, said, c.says)
			for _, form := range []string{fakeExposed, base64.StdEncoding.EncodeToString([]byte(fakeExposed)), base64.RawStdEncoding.EncodeToString([]byte(fakeExposed))} {
				assert.NotContains(t, report, form, "the report holds the secret")
			}
		})
	}
}

// A server whose own tools carry its git secret, as the engine's do through
// their scoped helper, lists the tools its `operations` name: one that
// lists git_fetch and says the secret serves git_push too, which it does
// not list, fails SecretsAreRedacted. (One that lists neither tool has the
// secret attached outside the machine, and passes: the conformance
// package's broken server holds that side.)
func TestTheCheckerHoldsAGitSecretToTheToolsThatCarryIt(t *testing.T) {
	t.Parallel()
	f, _ := gatedFixture(t, enginetest.MadeUpCredential, false)
	require.Contains(t, f.names(), "git_fetch")
	require.NotContains(t, f.names(), "git_push")
	c, _ := secretsRun(t, f.reg, nil)
	assert.NotEqual(t, conformance.Failed, c.Status, "the engine's own: %v", c.Failures)
	claims := func(c *intercepted) (any, error) {
		m, ref := c.real()
		m["secrets"].([]any)[0].(map[string]any)["operations"] = []any{"git_fetch", "git_push"}
		return answerOf(m, ref)
	}
	c, _ = secretsRun(t, broken(t, f.reg, f.sp.Root, "workspace", claims, nil), nil)
	assert.Equal(t, conformance.Failed, c.Status, "%s", c.Reason)
	assert.Contains(t, strings.Join(c.Failures, "\n"),
		"is a git secret for git_push, which the server does not list, while it lists git_fetch: its own tools carry its git secrets")
}
