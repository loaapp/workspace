package engine_test

import (
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/gitws"
)

// A command can write the repository's own configuration; the push
// operation refuses a repository whose configuration steers where git
// goes, names the key, and sends nothing to either repository.
func TestAPushIsRefusedWhereTheRepositorysConfigurationSteersIt(t *testing.T) {
	for _, c := range []struct{ name, key string }{
		{"pushurl", "remote.origin.pushurl"},
		{"insteadof", "insteadof"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newGitFixture(t) // the mirror is shared, and so is what is written in it
			name := "p.s" + c.name
			sp, err := f.open(t, name, openInput{})
			require.NoError(t, err)
			fixCalc(t, sp.Root)
			require.Nil(t, f.do(t, name, "c1", "commit", map[string]any{"message": "fix"}).Error)
			elsewhere := enginetest.BareRemote(t)
			elsewhereRefs := enginetest.Git(t, elsewhere, "for-each-ref")
			originRefs := enginetest.Git(t, f.Remote, "for-each-ref")
			if c.name == "pushurl" {
				enginetest.Git(t, sp.Root, "config", "remote.origin.pushurl", elsewhere)
			} else {
				enginetest.Git(t, sp.Root, "config", "url."+elsewhere+".insteadOf", f.Remote)
			}

			push := f.do(t, name, "c2", "push", nil)
			require.NotNil(t, push.Error, "the push was made")
			assert.Equal(t, gitws.CodeSteered, push.Error.Code)
			assert.Contains(t, push.Error.Reason, c.key)
			_, err = f.eng(t, name).PushPlan(t.Context())
			require.Error(t, err, "the plan was made")
			assert.Contains(t, err.Error(), c.key)
			assert.Equal(t, elsewhereRefs, enginetest.Git(t, elsewhere, "for-each-ref"), "the other repository changed")
			assert.Equal(t, originRefs, enginetest.Git(t, f.Remote, "for-each-ref"), "the origin changed")
			assert.Error(t, exec.Command(enginetest.GitBin(t), "-C", elsewhere, "rev-parse", "--verify", "refs/heads/"+sp.Branch).Run())
		})
	}
}
