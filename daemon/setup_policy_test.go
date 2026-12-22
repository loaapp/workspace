package daemon_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/enginetest"
)

// The policy a spec may carry (docs/serve.md, "The policy a spec may add"):
// deny_read and protect add to the daemon's own. The spec tightens and never
// loosens, and what it adds is in force before the first call. (A check is
// not the spec's: the tools of workspace/1 do not run the engine's
// per-language check, and a call brings its own.)

func setPolicy(key string, v any) func(map[string]any) {
	return func(m map[string]any) { m[key] = v }
}

// A deny_read pattern of the spec hides a path from the first call, and the
// daemon's own pattern still hides what it did: the spec adds to it.
func TestASpecsDenyReadHidesAPathFromTheFirstCallAndAddsToTheConfigurations(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "deny_read: ['*.secret']\n")
	r := s.start(t)
	r.ready(t, setPolicy("deny_read", []any{"cal?.go"}))
	session := r.connect(t)
	require.NoError(t, os.WriteFile(filepath.Join(s.root, "made.secret"), []byte("MADE-UP-CONTENT\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(s.root, "visible.txt"), []byte("a visible file\n"), 0o644))

	for _, path := range []string{"calc.go", "made.secret"} {
		out, refusedIt := calledMeta(t, session, "read", map[string]any{"path": path}, nil)
		require.True(t, refusedIt, "%s: %s", path, out)
		assert.NotContains(t, out, "MADE-UP-CONTENT")
		assert.NotContains(t, out, "cal?.go", "a hidden pattern is never named to a model")
		assert.NotContains(t, out, "*.secret")
	}
	out, refusedIt := calledMeta(t, session, "read", map[string]any{"path": "visible.txt"}, nil)
	require.False(t, refusedIt, out)
	out, refusedIt = calledMeta(t, session, "glob", map[string]any{"pattern": "**"}, nil)
	require.False(t, refusedIt, out)
	assert.NotContains(t, out, "calc.go")
	assert.NotContains(t, out, "made.secret")
	assert.Contains(t, out, "visible.txt")
	require.NoError(t, r.stop())
}

// A protect name of the spec is written by no tool, beside the daemon's own.
func TestASpecsProtectNamesAreWrittenByNoTool(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "protect: [kept.txt]\n")
	r := s.start(t)
	r.ready(t, setPolicy("protect", []any{"calc.go"}))
	session := r.connect(t)
	for _, path := range []string{"calc.go", "kept.txt"} {
		out, refusedIt := calledMeta(t, session, "write", map[string]any{"path": path, "content": "x\n"}, nil)
		require.True(t, refusedIt, "%s: %s", path, out)
		assert.Contains(t, out, "is protected", path)
	}
	out, refusedIt := calledMeta(t, session, "write", map[string]any{"path": "free.txt", "content": "x\n"}, nil)
	require.False(t, refusedIt, out)
	require.NoError(t, r.stop())
}

// Each field of the policy is part of the setup's identity: the same again
// is the status (in any order), another is conflict.setup_differs naming the
// field and no value.
func TestThePolicyIsPartOfTheSetupsIdentity(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t, setPolicy("deny_read", []any{"b-made-up-*", "a-made-up-*"}), setPolicy("protect", []any{"one", "two"}))

	same := r.put(t, s.spec(setPolicy("deny_read", []any{"a-made-up-*", "b-made-up-*", "a-made-up-*"}), setPolicy("protect", []any{"two", "one"})))
	assert.Equal(t, http.StatusOK, same.status, "the same policy in another order is the same setup: %s", same.text)

	for field, change := range map[string]func(map[string]any){
		"deny_read": setPolicy("deny_read", []any{"a-made-up-*"}),
		"protect":   setPolicy("protect", []any{"one"}),
	} {
		a := r.put(t, s.spec(setPolicy("deny_read", []any{"a-made-up-*", "b-made-up-*"}), setPolicy("protect", []any{"one", "two"}), change))
		assert.Equal(t, http.StatusConflict, a.status, "%s: %s", field, a.text)
		ref := refused(t, a, "conflict.setup_differs")
		assert.Equal(t, field, ref.Now[len(ref.Now)-len(field):], "the parts that differ end with %s: %q", field, ref.Now)
		assert.NotContains(t, a.text, "made-up-*", "names only, never values")
	}
	none := r.put(t, s.spec())
	assert.Equal(t, http.StatusConflict, none.status, "a spec with no policy is not one that had one: %s", none.text)
	require.NoError(t, r.stop())
}

// The policy is kept with the record and holds after a restart, with no new
// setup.
func TestThePolicyHoldsAfterARestart(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t, setPolicy("deny_read", []any{"cal?.go"}), setPolicy("protect", []any{"kept.txt"}))
	require.NoError(t, r.stop())

	r2 := s.start(t)
	r2.until(t, "ready")
	session := r2.connect(t)
	out, refusedIt := calledMeta(t, session, "read", map[string]any{"path": "calc.go"}, nil)
	require.True(t, refusedIt, out)
	out, refusedIt = calledMeta(t, session, "write", map[string]any{"path": "kept.txt", "content": "x\n"}, nil)
	require.True(t, refusedIt, out)
	assert.Contains(t, out, "is protected")
	require.NoError(t, r2.stop())
}

// The status says the shape of the policy: how many patterns hide paths (the
// daemon's and the spec's), how many names are protected, which languages

func TestTheStatusSaysThePolicysShapeAndNamesNoHiddenPattern(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "deny_read: ['*.secret']\n")
	r := s.start(t)
	before := r.status(t)
	assert.NotContains(t, before.json, "policy", "nothing is placed, and nothing is said of a policy")
	ready := r.ready(t, setPolicy("deny_read", []any{"customers-made-up-*", "cal?.go"}), setPolicy("protect", []any{"kept.txt"}))
	pol, ok := ready.json["policy"].(map[string]any)
	require.True(t, ok, ready.text)
	deny, _ := pol["deny_read"].(map[string]any)
	assert.EqualValues(t, 1, deny["configured"], ready.text)
	assert.EqualValues(t, 2, deny["spec"], ready.text)
	prot, _ := pol["protect"].(map[string]any)
	assert.EqualValues(t, 0, prot["configured"], ready.text)
	assert.EqualValues(t, 1, prot["spec"], ready.text)
	for _, never := range []string{"customers-made-up", "cal?.go", "*.secret", "kept.txt"} {
		assert.NotContains(t, ready.text, never)
		for _, said := range s.answers {
			assert.NotContains(t, said, never, "no answer of the daemon names it")
		}
	}
	require.NoError(t, r.stop())
}

// The policy's faults are the spec's: a 400 naming the field and saying no
// value, before anything is done.
func TestAPolicyThatDoesNotFitIsRefusedWithItsField(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	many := make([]any, 129)
	for i := range many {
		many[i] = "made-up-" + strings.Repeat("x", i+1)
	}
	for name, tc := range map[string]struct {
		change func(map[string]any)
		field  string
	}{
		"an empty deny_read pattern":           {setPolicy("deny_read", []any{" "}), "deny_read"},
		"a deny_read glob that does not parse": {setPolicy("deny_read", []any{"made-up-[z-a]"}), "deny_read"},
		"too many deny_read patterns":          {setPolicy("deny_read", many), "deny_read"},
		"a very long deny_read pattern":        {setPolicy("deny_read", []any{strings.Repeat("x", 600)}), "deny_read"},
		"deny_read that is no list":            {setPolicy("deny_read", "made-up"), "deny_read"},
		"a protect that is a path":             {setPolicy("protect", []any{"ci/made-up.yaml"}), "protect"},
		"a protect that is a pattern":          {setPolicy("protect", []any{"*.made-up"}), "protect"},
		"too many protect names":               {setPolicy("protect", many), "protect"},
	} {
		a := r.put(t, s.spec(tc.change))
		assert.Equal(t, http.StatusBadRequest, a.status, "%s: %s", name, a.text)
		ref := refused(t, a, "req.invalid.params")
		assert.Equal(t, tc.field, ref.Details["field"], "%s: %s", name, a.text)
		assert.NotContains(t, a.text, "made-up", name)
	}
	assert.Equal(t, "unplaced", r.status(t).json["state"])
	assert.Empty(t, rootEntries(t, s.root))
	require.NoError(t, r.stop())
}

// What could end a pattern in the sandbox's profile is never taken: a quote,
// and a control character, in either list. Whatever the engine would then do
// with the text, the spec does not reach it.
func TestAPolicyNeverCarriesWhatCouldEndAPatternInTheSandbox(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	for name, entry := range map[string]string{
		"a quote":                 `made-up"x`,
		"a rule built of a group": `x" {begin {allow file-write-data file-write-create file-write-unlink} "y"} "x`,
		"a newline":               "made-up\nx",
		"a tab":                   "made-up\tx",
		"a NUL":                   "made-up\x00x",
	} {
		for _, key := range []string{"deny_read", "protect"} {
			a := r.put(t, s.spec(setPolicy(key, []any{entry})))
			assert.Equal(t, http.StatusBadRequest, a.status, "%s in %s: %s", name, key, a.text)
			ref := refused(t, a, "req.invalid.params")
			assert.Equal(t, key, ref.Details["field"], "%s in %s", name, key)
			assert.NotContains(t, a.text, "allow file-write", "%s in %s", name, key)
			assert.NotContains(t, a.text, "made-up", "%s in %s", name, key)
		}
	}
	assert.Equal(t, "unplaced", r.status(t).json["state"])
	assert.Empty(t, rootEntries(t, s.root))
	require.NoError(t, r.stop())
}

// White space around an entry would make a pattern that matches nothing
// without saying so: it is refused, not trimmed.
func TestWhiteSpaceAroundAPolicyEntryIsRefused(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	for _, entry := range []string{" made-up", "made-up ", " made-up"} {
		for _, key := range []string{"deny_read", "protect"} {
			a := r.put(t, s.spec(setPolicy(key, []any{entry})))
			assert.Equal(t, http.StatusBadRequest, a.status, "%q in %s: %s", entry, key, a.text)
			assert.Equal(t, key, refused(t, a, "req.invalid.params").Details["field"])
		}
	}
	require.NoError(t, r.stop())
}

// Spellings the engine reads as one pattern are one entry of the setup's
// identity: a leading or a trailing slash where the pattern is anchored
// anyway, and the composed and the decomposed form of an accented letter. (A
// pattern in another case is another entry: whether it matches the same files
// is the volume's to say, and the daemon does not guess.)
func TestSpellingsOfOnePolicyAreOneSetup(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	cafeNFC, cafeNFD := "café", "café"
	r.ready(t, setPolicy("deny_read", []any{"secrets/**", cafeNFC + "-*"}), setPolicy("protect", []any{cafeNFC}))
	for name, change := range map[string]func(map[string]any){
		"a leading slash":  setPolicy("deny_read", []any{"/secrets/**", cafeNFC + "-*"}),
		"a trailing slash": setPolicy("deny_read", []any{"secrets/**/", cafeNFC + "-*"}),
		"decomposed":       setPolicy("deny_read", []any{"secrets/**", cafeNFD + "-*"}),
	} {
		a := r.put(t, s.spec(setPolicy("protect", []any{cafeNFD}), change))
		assert.Equal(t, http.StatusOK, a.status, "%s is the same setup: %s", name, a.text)
	}
	// a pattern with no slash inside is anchored by its leading slash alone: another pattern
	b := r.put(t, s.spec(setPolicy("deny_read", []any{"secrets/**", cafeNFC + "-*", "/x"}), setPolicy("protect", []any{cafeNFC})))
	assert.Equal(t, http.StatusConflict, b.status, b.text)
	require.NoError(t, r.stop())
}

// A path a spec hides is counted and never named by any surface a model
// reads: git's status and diff, and a commit that would carry it; and one
// that is both hidden and protected is hidden.
func TestAPathTheSpecHidesIsNamedBySurfaceNone(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t, setPolicy("deny_read", []any{"customers-made-up-*"}), setPolicy("protect", []any{"customers-made-up-1.txt"}))
	session := r.connect(t)
	require.NoError(t, os.WriteFile(filepath.Join(s.root, "customers-made-up-1.txt"), []byte("MADE-UP-CONTENT\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(s.root, "customers-made-up-2.txt"), []byte("MADE-UP-CONTENT\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(s.root, "visible.txt"), []byte("a visible file\n"), 0o644))
	never := func(what, out string) {
		t.Helper()
		for _, leak := range []string{"customers-made-up", "MADE-UP-CONTENT", "deny_read"} {
			assert.NotContains(t, out, leak, what)
		}
	}
	out, refusedIt := calledMeta(t, session, "git_status", nil, nil)
	require.False(t, refusedIt, out)
	never("git_status", out)
	assert.Contains(t, out, `"hidden":2`)
	assert.Contains(t, out, "visible.txt")
	out, refusedIt = calledMeta(t, session, "git_diff", nil, nil)
	require.False(t, refusedIt, out)
	never("git_diff", out)
	out, refusedIt = calledMeta(t, session, "git_commit", map[string]any{"message": "all"}, nil)
	require.True(t, refusedIt, out)
	never("git_commit", out)
	assert.Contains(t, out, "2 paths")
	// hidden and protected: the file tools say hidden, which names nothing
	out, refusedIt = calledMeta(t, session, "write", map[string]any{"path": "customers-made-up-1.txt", "content": "x\n"}, nil)
	require.True(t, refusedIt, out)
	assert.Contains(t, out, "hides")
	require.NoError(t, r.stop())
}

// A restart in the middle of a placement, and then a different spec (which
// is taken, since no tool has run): the policy that holds is the new one's,
// and the status counts it.
func TestARestartMidPlacementThenAChangedPolicyHoldsTheNewOne(t *testing.T) {
	held, release := make(chan struct{}), make(chan struct{})
	var once, closed sync.Once
	s := newSetupPlace(t, func(enginetest.GitRequest) {
		once.Do(func() { close(held); <-release })
	}, nil, "")
	t.Cleanup(func() { closed.Do(func() { close(release) }) })
	r := s.start(t)
	a := r.put(t, s.spec(setPolicy("deny_read", []any{"cal?.go"})))
	require.Equal(t, http.StatusAccepted, a.status, a.text)
	<-held
	require.NoError(t, r.stop())
	closed.Do(func() { close(release) })
	require.NoError(t, os.MkdirAll(filepath.Join(s.root, ".git"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(s.root, ".git", "partial"), []byte("half\n"), 0o644))

	r2 := s.start(t)
	assert.Equal(t, "credential", r2.status(t).json["need"])
	r2.put(t, s.spec(setPolicy("deny_read", []any{"other-*.go"}), setPolicy("protect", []any{"kept.txt"})))
	ready := r2.until(t, "ready")
	pol := ready.json["policy"].(map[string]any)
	assert.EqualValues(t, 1, pol["deny_read"].(map[string]any)["spec"])
	assert.EqualValues(t, 1, pol["protect"].(map[string]any)["spec"])
	session := r2.connect(t)
	out, refusedIt := calledMeta(t, session, "read", map[string]any{"path": "calc.go"}, nil)
	require.False(t, refusedIt, "the first spec's pattern is not in force: %s", out)
	require.NoError(t, os.WriteFile(filepath.Join(s.root, "other-made-up.go"), []byte("package calc\n"), 0o644))
	out, refusedIt = calledMeta(t, session, "read", map[string]any{"path": "other-made-up.go"}, nil)
	require.True(t, refusedIt, "the second's is: %s", out)
	out, refusedIt = calledMeta(t, session, "write", map[string]any{"path": "kept.txt", "content": "x\n"}, nil)
	require.True(t, refusedIt, out)
	// and it holds after another restart, with no new setup
	require.NoError(t, r2.stop())
	r3 := s.start(t)
	r3.until(t, "ready")
	out, refusedIt = calledMeta(t, r3.connect(t), "read", map[string]any{"path": "other-made-up.go"}, nil)
	require.True(t, refusedIt, out)
	require.NoError(t, r3.stop())
}
