package files

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The protected list the sandbox mirrors (ProtectedNames) is the list the
// write rule refuses: every name, at the root and below it, is refused for a
// write, so the OS profile and the Go rule never drift apart.
func TestProtectedNamesAreWhatAWriteRefuses(t *testing.T) {
	tr, _ := newTree(t, Options{})
	names := ProtectedNames()
	require.NotEmpty(t, names)
	for _, n := range names {
		rel := strings.ReplaceAll(n, "*", ".local")
		for _, p := range []string{rel + "/x", "sub/" + rel + "/x"} {
			_, _, err := tr.Resolve(p, true)
			if strings.HasPrefix(n, ".env") {
				requireCode(t, err, "auth.forbidden.deny_read") // hidden wins over protected
				continue
			}
			requireCode(t, err, "auth.forbidden.protected_path")
		}
	}
	assert.Contains(t, names, ".git")
	assert.Contains(t, names, ".github/workflows")
}

// GlobBody is the deny_read glob as a regular expression's body: what the
// Seatbelt profile matches a path against.
func TestGlobBodyMatchesAsTheRuleDoes(t *testing.T) {
	cases := map[string][2][]string{
		"*.pem":      {{"a.pem", "x.pem"}, {"a.pemx", "d/a.pem"}},
		"secrets/**": {{"secrets/a", "secrets/b/c"}, {"x/secrets/a"}},
		"{a,b}.key":  {{"a.key", "b.key"}, {"c.key"}},
		"id_?sa":     {{"id_rsa"}, {"id_ecdsa"}},
		".env*":      {{".env", ".env.local"}, {"x.env"}},
	}
	for g, c := range cases {
		body, err := GlobBody(g)
		require.NoError(t, err, g)
		re := regexp.MustCompile("^" + body + "$")
		for _, s := range c[0] {
			assert.True(t, re.MatchString(s), "%s should match %s", g, s)
		}
		for _, s := range c[1] {
			assert.False(t, re.MatchString(s), "%s should not match %s", g, s)
		}
	}
}

// A protected name written composed matches the path a volume keeps
// decomposed, and the other way round.
func TestAProtectedNameIsComposedBeforeItIsCompared(t *testing.T) {
	extra := map[string]string{"café": ""}
	for _, rel := range []string{"café/x.txt", "café/x.txt", "a/café"} {
		_, ok := protectedName(rel, false, extra)
		assert.True(t, ok, "%q", rel)
	}
	_, ok := protectedName("cafe/x.txt", false, extra)
	assert.False(t, ok)
	_, ok = protectedName("café/x.txt", false, map[string]string{"café": ""})
	assert.True(t, ok, "the name decomposed, the path composed")
}
