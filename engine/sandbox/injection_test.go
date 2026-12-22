package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/files"
)

// The names a hostile configuration may hold. The first two are the escape
// of a Seatbelt profile: a quote ends the regex literal, the rest is read as
// the profile's own rules, and a group (`{...}` is a parenthesis in the
// regex the glob becomes) gives it the parentheses it needs. The rest are
// the other characters a profile or an argument list must never be handed.
func hostileNames() map[string]string {
	return map[string]string{
		"a quote that ends the literal":           `x"))(allow file-write-data)(deny file-read* (regex #"y`,
		"a rule built of a group, as an argument": `x" {begin {allow file-write-data file-write-create file-write-unlink} "y"} "x`,
		"a plain quote":                           `a"b`,
		"a newline":                               "a\nb",
		"a carriage return":                       "a\rb",
		"a NUL":                                   "a\x00b",
		"a tab":                                   "a\tb",
		"a quote after a backslash":               `a\"b`,
	}
}

// The profile builder refuses each hostile name, whichever list it comes in,
// and never writes it: the escape is no profile at all.
func TestTheProfileRefusesWhatCouldEndAPattern(t *testing.T) {
	l := newLayout(t)
	for what, name := range hostileNames() {
		for list, set := range map[string]func(*Policy){
			"protected": func(p *Policy) { p.Protected = []string{name} },
			"deny_read": func(p *Policy) { p.DenyRead = []string{name} },
			"writable":  func(p *Policy) { p.Browser, p.Writable = true, []string{"/private/var/folders/" + name} },
		} {
			p := l.policy()
			set(&p)
			prof, err := Profile(p)
			require.Error(t, err, "%s in %s: %s", what, list, prof)
			assert.NotContains(t, prof, "allow file-write-data", "%s in %s", what, list)
			assert.NotContains(t, err.Error(), "allow file-write", "the refusal does not repeat the name: %s in %s", what, list)
		}
	}
	// the same policy without the hostile name is a profile, and every pattern in it is in a literal
	prof, err := Profile(l.policy())
	require.NoError(t, err)
	assert.NotContains(t, prof, "allow file-write-data")
}

// Every other value the profile writes is quoted or refused: a directory of
// the policy with a quote, a backslash or a newline in it, and a proxy whose
// port is no number.
func TestTheProfileRefusesAHostilePathAndPort(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	l := newLayout(t)
	for what, name := range map[string]string{"a quote": `a"b`, "a newline": "a\nb", "a backslash": `a\b`, "a NUL": "a\x00b"} {
		dir := filepath.Join(base, name)
		if what == "a NUL" {
			continue // no path holds a NUL; the profile's own check is held by the hostile-names test
		}
		require.NoError(t, os.MkdirAll(dir, 0o755), what)
		for field, set := range map[string]func(*Policy){
			"root": func(p *Policy) { p.Root = dir }, "temp": func(p *Policy) { p.Temp = dir },
			"readable": func(p *Policy) { p.Readable = []string{dir} }, "hidden": func(p *Policy) { p.Hidden = []string{dir} },
		} {
			p := l.policy()
			set(&p)
			_, err := Profile(p)
			require.Error(t, err, "%s in %s", what, field)
		}
	}
	for what, proxy := range map[string]string{"text": "127.0.0.1:80)(allow file-write-data", "a quote": `127.0.0.1:80"`, "empty": "127.0.0.1:", "too big": "127.0.0.1:99999", "signed": "127.0.0.1:+80"} {
		p := l.policy()
		p.Network.Proxy = proxy
		_, err := Profile(p)
		assert.Error(t, err, what)
	}
	p := l.policy()
	p.Network.Proxy = "127.0.0.1:8080"
	_, err = Profile(p)
	assert.NoError(t, err)
}

// The paths a strategy is given for its endpoint, its ports and their mirror
// are values of arguments and parts of the profile: absolute, with no quote,
// backslash or control character.
func TestTheEndpointsPathsAreAbsoluteAndPlain(t *testing.T) {
	l := newLayout(t)
	for what, set := range map[string]func(*Policy){
		"a relative socket":   func(p *Policy) { p.Network.Socket = "-x" },
		"a flag as a ports":   func(p *Policy) { p.Network.Ports = "--bind" },
		"a quote in mirror":   func(p *Policy) { p.Network.Mirror = `/tmp/a"b` },
		"a newline in socket": func(p *Policy) { p.Network.Socket = "/tmp/a\nb" },
	} {
		p := l.policy()
		set(&p)
		_, err := resolve(p)
		assert.Error(t, err, what)
	}
}

// A glob Go's regexp does not compile is refused where it is said, and is no
// panic where a clone is walked for the paths bubblewrap covers.
func TestAGlobThatDoesNotCompileIsRefusedNotAPanic(t *testing.T) {
	l := newLayout(t)
	p := l.policy()
	p.DenyRead = []string{"made-up-[z-a]"}
	_, err := resolve(p)
	_, perr := Profile(p)
	assert.Error(t, perr)
	assert.NotPanics(t, func() { _, _ = BubblewrapStrategy("/usr/bin/bwrap", nil).Prepare(p) })
	_ = err
}

// A protected name the engine's own rule would refuse is refused by the
// sandbox as well, where it was once dropped without a word.
func TestAProtectedNameThatIsNoNameIsRefused(t *testing.T) {
	l := newLayout(t)
	for _, name := range []string{`a"b`, "a\nb", "a/b", "*.x", ""} {
		p := l.policy()
		p.Protected = []string{name}
		_, err := resolve(p)
		assert.Error(t, err, "%q", name)
	}
}

// What bubblewrap is given: a file of the clone whose name is hostile (a
// command can make any name) that a rule covers is one argument of its own,
// absolute, and no name splits into two or becomes a flag.
func TestBubblewrapIsGivenEachPathAsOneAbsoluteArgument(t *testing.T) {
	l := newLayout(t)
	names := []string{"-x.pem", "a:b.pem", "a b.pem", "a\nb.pem", `a"b.pem`, "--bind.pem"}
	for _, n := range names {
		require.NoError(t, os.WriteFile(filepath.Join(l.root, n), []byte("x"), 0o644), "%q", n)
	}
	r, err := BubblewrapStrategy("/usr/bin/bwrap", nil).Prepare(l.policy())
	require.NoError(t, err)
	argv := r.Wrap([]string{"true"}, l.root)
	sep := len(argv) - 2
	for argv[sep] != "--" {
		sep--
	}
	args := argv[1:sep]
	seen := 0
	for i, a := range args {
		if strings.HasPrefix(a, "--") {
			continue
		}
		prev := args[i-1]
		if prev == "--ro-bind" || prev == "--bind" || prev == "--ro-bind-try" || prev == "--tmpfs" || prev == "--chdir" {
			assert.True(t, filepath.IsAbs(a), "%q follows %s: a path is absolute, never a flag", a, prev)
		}
		if strings.HasSuffix(a, ".pem") {
			seen++
		}
	}
	assert.GreaterOrEqual(t, seen, len(names), "each hostile name is bound as one argument (once as a source or the same again as its destination)")
	for _, a := range args {
		assert.False(t, strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--"), "no argument is a short flag: %q", a)
	}
}

// Live (Seatbelt where the machine has it, bubblewrap where it has that): the escape, run. A command confined under a policy that holds the
// hostile protected name could write outside the workspace before the
// profile builder refused it. It is refused now; and where a profile did get
// built, nothing outside is writable.
func TestAHostileProtectedNameCannotWidenTheSeatbeltSandbox(t *testing.T) {
	s := strategyUnderTest(t)
	l := newLayout(t)
	for what, name := range hostileNames() {
		for list, set := range map[string]func(*Policy){
			"protected": func(p *Policy) { p.Protected = []string{name} },
			"deny_read": func(p *Policy) { p.DenyRead = []string{name} },
		} {
			p := l.policy()
			set(&p)
			r, err := s.Prepare(p)
			// the right answer is a refusal at Prepare; where a strategy did build one, nothing outside is writable
			if !assert.Error(t, err, "%s in %s: the policy is refused, not built", what, list) {
				out, code := sh(t, r, l.root, baseEnv(l), "echo escaped > "+filepath.Join(l.outside, "x.txt"))
				r.Close()
				assert.NotEqual(t, 0, code, "%s in %s: a write outside the workspace succeeded: %s", what, list, out)
			}
			assert.NoFileExists(t, filepath.Join(l.outside, "x.txt"), "%s in %s", what, list)
		}
	}
}

// The engine's own validators refuse the same names, so that every embedder
// of the engine, and not this package alone, does.
func TestTheEnginesValidatorsRefuseAQuoteAndAControlCharacter(t *testing.T) {
	for what, name := range hostileNames() {
		assert.False(t, files.ProtectedName(name), "ProtectedName: %s", what)
		_, err := files.HiddenMatcher([]string{name})
		assert.Error(t, err, "HiddenMatcher: %s", what)
		assert.NotEmpty(t, files.PatternFault(name), "PatternFault: %s", what)
	}
	assert.True(t, files.ProtectedName("deploy.yaml"))
	assert.Empty(t, files.PatternFault("secrets/**/*.pem"))
	_, err := files.HiddenMatcher([]string{"secrets/**/*.pem", "{a,b}.key", `with\ space`})
	assert.NoError(t, err)
	_ = fmt.Sprint
}

// regexLiteral refuses a body whose last character is a backslash that is
// not itself escaped: before the closing quote it would escape the quote.
func TestARegexBodyEndingInAnOpenBackslashIsRefused(t *testing.T) {
	for body, ok := range map[string]bool{`a\`: false, `a\\\`: false, `a\\`: true, `a\.`: true, `a$`: true, ``: true} {
		_, err := regexLiteral("a pattern", body)
		assert.Equal(t, ok, err == nil, "%q", body)
	}
}

// A protected name that does not compile is an error, not a rule dropped.
func TestAProtectedRuleThatDoesNotCompileIsAnError(t *testing.T) {
	_, err := protectedRules([]string{"a", `b"c`})
	assert.Error(t, err)
	rules, err := protectedRules([]string{"deploy.yaml"})
	require.NoError(t, err)
	assert.NotEmpty(t, rules)
}

// A class's `]`, `[` and `\` mean one thing to the tool layer's matcher and
// another to the OS's regular expression, so a glob that has one in a class
// is not taken, in either place.
func TestAGlobClassWithABracketOrABackslashIsRefused(t *testing.T) {
	for _, g := range []string{"[]a]b", "[a\\]b", "x[[]y", "[!]]z", "[(?:a]"} {
		assert.NotEmpty(t, files.PatternFault(g), "%q", g)
		_, err := files.HiddenMatcher([]string{g})
		assert.Error(t, err, "%q", g)
		p := newLayout(t).policy()
		p.DenyRead = []string{g}
		_, err = Profile(p)
		assert.Error(t, err, "%q", g)
	}
	for _, g := range []string{"[ab]c", "[a-z]*", "[!x]data", "{a,b}[0-9]", `with\ space`, `a\[b`} {
		assert.Empty(t, files.PatternFault(g), "%q", g)
	}
}

// The OS rule and the tool layer's matcher agree. For each accepted pattern
// and path: the path is hidden (or protected) for the matcher exactly when a
// confined command cannot write it, and a neighbour that is not stays
// writable. A pattern heavy in regex syntax (groups, classes, `**`, a
// backslash, characters a regular expression gives a meaning) is the case
// that would show a rule that means something else.
func TestTheOSRuleAndTheMatcherAgree(t *testing.T) {
	s := strategyUnderTest(t)
	type c struct {
		pattern string
		paths   map[string]bool // path -> hidden
	}
	deny := []c{
		{"secrets/**", map[string]bool{"secrets/a.txt": true, "secrets/d/e.txt": true, "other/a.txt": false, "secretsx/a.txt": false}},
		{"*.{crt,cer}", map[string]bool{"a.crt": true, "x/b.cer": true, "c.txt": false, "d.crtx": false}},
		{"kid_[ab]*", map[string]bool{"kid_a1": true, "d/kid_b": true, "kid_c": false}},
		{"{a,b}/c?.txt", map[string]bool{"a/c1.txt": true, "b/cx.txt": true, "a/c12.txt": false, "d/c1.txt": false}},
		{`with\ space`, map[string]bool{"with space": true, "withspace": false}},
		{"[!x]data", map[string]bool{"adata": true, "xdata": false}},
		{"a.b", map[string]bool{"a.b": true, "aXb": false}},
		{"p+q(1)$", map[string]bool{"p+q(1)$": true, "ppq1": false, "pq(1)$": false}},
		{"**/deep.txt", map[string]bool{"deep.txt": true, "a/b/deep.txt": true, "a/deep.txtx": false}},
	}
	protect := []c{
		{"a+b", map[string]bool{"a+b": true, "d/a+b": true, "aab": false}},
		{"x(1)", map[string]bool{"x(1)": true, "x1": false}},
		{"c$d", map[string]bool{"c$d": true, "cd": false}},
		{"e.f", map[string]bool{"e.f": true, "eXf": false}},
		{"g^h", map[string]bool{"g^h": true, "gh": false}},
		{"i|j", map[string]bool{"i|j": true, "i": false, "j": false}},
		{"café", map[string]bool{"café": true, "cafe": false}},
	}
	for kind, cases := range map[string][]c{"deny_read": deny, "protect": protect} {
		for _, tc := range cases {
			l := newLayout(t)
			p := l.policy()
			p.DenyRead = nil
			if kind == "deny_read" {
				p.DenyRead = []string{tc.pattern}
			} else {
				p.Protected = []string{tc.pattern}
			}
			for rel := range tc.paths {
				abs := filepath.Join(l.root, filepath.FromSlash(rel))
				require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o755))
				require.NoError(t, os.WriteFile(abs, []byte("x\n"), 0o644))
			}
			var matches func(string) bool
			if kind == "deny_read" {
				m, err := files.HiddenMatcher([]string{tc.pattern})
				require.NoError(t, err, tc.pattern)
				matches = func(rel string) bool { _, ok := m(rel); return ok }
			} else {
				matches = func(rel string) bool {
					_, ok := files.ProtectedPath(rel, false, map[string]string{tc.pattern: ""}, func(string) bool { return false })
					return ok
				}
			}
			r, err := s.Prepare(p)
			require.NoError(t, err, "%s %q", kind, tc.pattern)
			for rel, hidden := range tc.paths {
				assert.Equal(t, hidden, matches(rel), "%s %q: the matcher on %q", kind, tc.pattern, rel)
				out, code := sh(t, r, l.root, baseEnv(l), "echo y >> "+shellQuote(rel))
				assert.Equal(t, hidden, code != 0, "%s %q: the OS rule on %q (exit %d: %s)", kind, tc.pattern, rel, code, out)
				// reads: a deny_read path is not readable, a neighbour is; a protected path is only not writable
				out, code = sh(t, r, l.root, baseEnv(l), "cat "+shellQuote(rel))
				assert.Equal(t, hidden && kind == "deny_read", code != 0, "%s %q: a read of %q (exit %d: %s)", kind, tc.pattern, rel, code, out)
			}
			r.Close()
		}
	}
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
