package files_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/files"
)

// What leaves the machine is judged with case folded everywhere, and with the
// trailing dots and spaces a case-insensitive volume would drop, whatever the
// volume the tree is on does.
func TestTheHiddenMatcherFoldsCaseAndTrailingDotsAndSpaces(t *testing.T) {
	m, err := files.HiddenMatcher([]string{"secrets/**"})
	require.NoError(t, err)
	for _, p := range []string{"server.pem", "Server.PEM", "a/b/Server.PEM", "server.pem.", "server.pem ", "a/.ENV", "Secrets/x.txt", "secrets/./x"} {
		_, ok := m(p)
		assert.True(t, ok, p)
	}
	for _, p := range []string{"calc.go", "pem", "secretsx/x.txt"} {
		_, ok := m(p)
		assert.False(t, ok, p)
	}
	rule, _ := m("Server.PEM")
	assert.Equal(t, "*.pem", rule)
}
