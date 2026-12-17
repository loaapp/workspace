package engine_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
)

// The strings of an engine's configuration that a tool's description says
// are bounded when the engine is made: past its bound, each is refused,
// naming its setting and the bound; at it, it is taken.
func TestAStringADescriptionSaysIsBoundedWhenTheEngineIsMade(t *testing.T) {
	at := func(n int) string { return strings.Repeat("a", n) }
	remote := func(n int) string { return "https://example.test/" + at(n-len("https://example.test/")) }
	for _, c := range []struct {
		field string
		set   func(f *enginetest.Fixture, n int)
		bound int
	}{
		{"remote.url", func(f *enginetest.Fixture, n int) { f.Config.Remote = &engine.Remote{URL: remote(n)} }, engine.MaxRemoteURL},
		{"author.name", func(f *enginetest.Fixture, n int) { f.Config.Author = gitws.Identity{Name: at(n), Email: "a@b.test"} }, engine.MaxAuthorName},
		{"author.email", func(f *enginetest.Fixture, n int) {
			f.Config.Author = gitws.Identity{Name: "A", Email: at(n-7) + "@b.test"}
		}, engine.MaxAuthorEmail},
		{"allow[0]", func(f *enginetest.Fixture, n int) { f.Policy.Allow = []string{at(n)} }, engine.MaxHost},
		{"env." + strings.Repeat("A", 65), func(f *enginetest.Fixture, n int) { f.Policy.Env = map[string]string{strings.Repeat("A", n): "x"} }, engine.MaxEnvName},
	} {
		t.Run(c.field, func(t *testing.T) {
			f := enginetest.NewFixture(t)
			c.set(f, c.bound+1)
			_, err := f.Open(t, "b.past", enginetest.Open{})
			require.Error(t, err)
			assert.True(t, fault.HasCode(err, "req.invalid"), "%v", err)
			assert.Contains(t, err.Error(), "at most")
			found := false
			for _, d := range fault.As(err).Details {
				found = found || d.Field == c.field
			}
			assert.True(t, found, "the setting is named: %v", err)
			g := enginetest.NewFixture(t)
			c.set(g, c.bound)
			sp, err := g.Open(t, "b.at", enginetest.Open{})
			require.NoError(t, err)
			_ = sp.Engine.Close(context.Background(), "")
		})
	}
}
