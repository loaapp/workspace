package files

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// No tool of the files answers a probe for a hidden name: glob, grep, list and
// outline never see what is hidden and count none of it, and stat and outline of a
// hidden path refuse it with the same words whether or not a file is there.
func TestNoFileToolAnswersAProbeForAHiddenName(t *testing.T) {
	tr, root := newTree(t, Options{DenyRead: []string{"secrets/**"}})
	put(t, root, "secrets/db.txt", "HIDDEN-CONTENT")
	put(t, root, "id_rsa_prod", "HIDDEN-CONTENT")
	put(t, root, "visible.txt", "a visible file")

	all := func(v any) string { raw, _ := json.Marshal(v); return string(raw) }
	for _, pat := range []string{"i*", "id_rsa_prod", "secrets/*", "**/db.txt", "*"} {
		g, err := tr.Glob(bg, GlobArgs{Pattern: pat})
		require.NoError(t, err)
		assert.NotContains(t, strings.Join(g.Paths, " "), "id_rsa", pat)
		assert.Equal(t, len(g.Paths), g.Total, "%q: nothing hidden is counted", pat)
	}
	gr, err := tr.Grep(bg, GrepArgs{Pattern: "HIDDEN-CONTENT", Mode: "files"})
	require.NoError(t, err)
	assert.Zero(t, gr.Total, "a search finds none of what is hidden, and counts none")
	l, err := tr.List(bg, ListArgs{Path: ".", Depth: 3})
	require.NoError(t, err)
	assert.NotContains(t, all(l), "id_rsa")
	assert.NotContains(t, all(l), "db.txt")
	assert.Equal(t, 1, l.Total, "visible.txt alone: a hidden entry is not counted")

	// the same refusal for a hidden path that is there and one that is not
	_, there := tr.Stat(bg, "id_rsa_prod")
	_, absent := tr.Stat(bg, "id_rsa_nothing")
	require.Error(t, there)
	require.Error(t, absent)
	assert.Equal(t, strings.ReplaceAll(there.Error(), "id_rsa_prod", "X"), strings.ReplaceAll(absent.Error(), "id_rsa_nothing", "X"))
	_, there = tr.Outline(bg, OutlineArgs{Path: "secrets/db.txt"})
	_, absent = tr.Outline(bg, OutlineArgs{Path: "secrets/none.txt"})
	require.Error(t, there)
	require.Error(t, absent)
	assert.Equal(t, strings.ReplaceAll(there.Error(), "db.txt", "X"), strings.ReplaceAll(absent.Error(), "none.txt", "X"))
}

// A write through a link whose target is hidden (and protected too, as the
// built-in `.env*` is) refuses with the path the caller gave, never the target.
func TestAWriteThroughALinkToAHiddenFileNamesNoTarget(t *testing.T) {
	tr, root := newTree(t, Options{DenyRead: []string{"secrets/**"}})
	put(t, root, ".env.prod-eu", "HIDDEN-CONTENT")
	put(t, root, "secrets/db.txt", "HIDDEN-CONTENT")
	require.NoError(t, os.Symlink(".env.prod-eu", filepath.Join(root, "innocent.txt")))
	require.NoError(t, os.Symlink("secrets/db.txt", filepath.Join(root, "other.txt")))
	for _, p := range []string{"innocent.txt", "other.txt"} {
		for _, write := range []bool{true, false} {
			_, _, err := tr.Resolve(p, write)
			de := requireCode(t, err, "auth.forbidden.deny_read")
			assert.NotContains(t, de.Reason, "prod-eu", p)
			assert.NotContains(t, de.Reason, "db.txt", p)
			assert.Contains(t, de.Reason, p)
		}
		_, werr := tr.Write(bg, WriteArgs{Path: p, Content: "x"})
		require.Error(t, werr)
		assert.NotContains(t, werr.Error(), "prod-eu")
		assert.NotContains(t, werr.Error(), "db.txt")
	}
}

// The rules are compared with the volume's case rule: on a volume that folds
// case a hidden path is hidden in any spelling.
func TestAHiddenPathIsHiddenInAnyCaseOnAVolumeThatFoldsCase(t *testing.T) {
	probe, root := newTree(t, Options{DenyRead: []string{"Secrets/**"}})
	tr, err := build(probe.o, root, true)
	require.NoError(t, err)
	for _, p := range []string{"secrets/db.txt", "SECRETS/DB.TXT", "Secrets/db.txt", ".ENV", "SERVER.PEM"} {
		_, _, err := tr.Resolve(p, false)
		requireCode(t, err, "auth.forbidden.deny_read")
	}
}

// Rules and paths are compared composed (NFC): a rule written one way hides the
// path spelled the other, whichever form the volume keeps.
func TestHiddenRulesAreComparedAfterUnicodeNormalisation(t *testing.T) {
	const composed, decomposed = "café", "café"
	for _, rule := range []string{composed + "/**", decomposed + "/**"} {
		tr, _ := newTree(t, Options{DenyRead: []string{rule}})
		for _, p := range []string{composed + "/x", decomposed + "/x"} {
			_, _, err := tr.Resolve(p, false)
			requireCode(t, err, "auth.forbidden.deny_read")
		}
		hides, err := HiddenMatcher([]string{rule})
		require.NoError(t, err)
		for _, p := range []string{composed + "/x", decomposed + "/x"} {
			_, ok := hides(p)
			assert.True(t, ok, "%q under %q", p, rule)
		}
	}
}
