package contract_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/tool"
)

// A secret that cannot be had now is a code of its own, which a retry may
// help, beside the one for a secret that is not there (§4, §8).
func TestACredentialThatCannotBeReachedIsACodeARetryMayHelp(t *testing.T) {
	assert.Equal(t, "unavailable.credential", contract.CodeCredentialUnavailable)
	assert.Contains(t, contract.Codes(), contract.CodeCredentialUnavailable)
	assert.Equal(t, tool.RetryYes, contract.Retry(contract.CodeCredentialUnavailable), "the source cannot be reached now: a retry may help")
	assert.Equal(t, tool.RetryNo, contract.Retry(contract.CodeNeedsCredential), "not there, or not granted: the owner acts")
	assert.Equal(t, "auth.forbidden.egress", contract.CodeForbiddenEgress)
	assert.Contains(t, contract.Codes(), contract.CodeForbiddenEgress)
	assert.Equal(t, tool.RetryNo, contract.Retry(contract.CodeForbiddenEgress), "a request the workspace may not send as it is")
	assert.Equal(t, []string{"git_fetch", "git_push"}, contract.GitOperations(), "the operations a git secret is used for, by the tools' names")
	seen := map[string]bool{}
	for _, c := range contract.Codes() {
		assert.False(t, seen[c], "%s is listed twice", c)
		seen[c] = true
	}
}

// A secret reaches the work in one of three ways (§6.1), and `workspace`'s
// result schema says them and what each entry carries.
func TestASecretReachesTheWorkInOneOfThreeWays(t *testing.T) {
	assert.Equal(t, []string{"exposed", "gated", "git"}, contract.Ways())
	secrets := contract.Workspace().Output["properties"].(map[string]any)["secrets"].(map[string]any)
	entry := secrets["items"].(map[string]any)
	props := entry["properties"].(map[string]any)
	how := props["how"].(map[string]any)
	assert.Equal(t, []any{"exposed", "gated", "git"}, how["enum"], "the three ways, and no other")
	assert.Equal(t, []string{"hosts", "how", "name", "operations", "variable"}, slices.Sorted(maps.Keys(props)),
		"an exposed entry says its variable, a gated one its hosts, a git one its operations")
	hosts := props["hosts"].(map[string]any)
	require.Equal(t, "array", hosts["type"])
	assert.Equal(t, "string", hosts["items"].(map[string]any)["type"])
	assert.NotContains(t, how["description"], "proxied")
}
