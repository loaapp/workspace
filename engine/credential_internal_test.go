package engine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
)

// The push credential is a reference in the policy, resolved through the
// embedder's resolver at the call that needs it. The scope it resolves in
// is the resolver's own: the engine hands it the reference and nothing else.
func TestThePushCredentialResolvesThroughTheEmbeddersResolver(t *testing.T) {
	var asked []string
	e := &Engine{policy: Policy{Auth: "secret:gh_token"}, d: Config{Secrets: func(_ context.Context, ref string) (string, error) {
		asked = append(asked, ref)
		if ref == "secret:gh_token" {
			return "app-token", nil
		}
		return "", fault.NotFound("secret", ref)
	}}}
	cred, err := e.credential(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "app-token", cred.Secret)
	assert.Equal(t, []string{"secret:gh_token"}, asked)

	e.policy.Auth = "secret:missing"
	_, err = e.credential(context.Background())
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, CodeCredential), "%v", err)
	assert.NotContains(t, err.Error(), "app-token")

	e.policy.Auth, e.d.Secrets = "", nil
	cred, err = e.credential(context.Background())
	require.NoError(t, err, "no reference: no credential, and no resolver needed")
	assert.Empty(t, cred.Secret)
	e.policy.Auth = "secret:gh_token"
	_, err = e.credential(context.Background())
	assert.True(t, fault.HasCode(err, CodeCredential), "a reference and no resolver: %v", err)
}
