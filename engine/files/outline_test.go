package files

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// entries is an outline's entries as "line kind name [in parent]".
func entries(r OutlineResult) []string {
	var out []string
	for _, e := range r.Entries {
		s := fmt.Sprintf("%d %s %s", e.Line, e.Kind, e.Name)
		if e.Parent != "" {
			s += " in " + e.Parent
		}
		out = append(out, s)
	}
	return out
}

func TestOutlineGo(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "calc.go", `package calc

import "fmt"

// Max is the most.
const Max = 10

const hidden = 1

var (
	Default = New()
	cache   = map[string]int{}
)

// Calc sums.
type Calc struct {
	n int
}

type Adder interface {
	Add(a, b int) int
}

type ID string

func New() *Calc { return &Calc{} }

func (c *Calc) Add(a, b int) int {
	return a + b
}

func (Calc) String() string { return fmt.Sprint("calc") }

func helper[T any](x T) T { return x }
`)
	r, err := tr.Outline(bg, OutlineArgs{Path: "calc.go"})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"6 const Max", "11 var Default", "16 struct Calc", "20 interface Adder", "24 type ID", "26 func New",
		"28 method Add in Calc", "32 method String in Calc", "34 func helper",
	}, entries(r))
	assert.Contains(t, r.Text, "calc.go\n")
	assert.Contains(t, r.Text, "28: func (c *Calc) Add(a, b int) int")
	assert.Contains(t, r.Text, "26: func New() *Calc", "the signature, not the body")
	assert.NotContains(t, r.Text, "return &Calc{}")
}

func TestOutlineTypeScriptAndJavaScript(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "src/app.ts", `import { x } from './x';

export interface Options {
  name: string;
  run(): void;
}

export type Mode = 'a' | 'b';

export enum Color { Red, Green }

const text = "class NotAClass { }";

export default class App extends Base {
  private count = 0;
  constructor(private o: Options) {
    super();
  }
  async start(): Promise<void> {
    if (this.count) {
      return;
    }
  }
  static make() { return new App({ name: 'x' }); }
  get size(): number { return 1; }
}

export function main(argv: string[]): number {
  return 0;
}

export const handler = async (req: Request) => {
  return new Response('ok');
};

function* gen() {}
`)
	r, err := tr.Outline(bg, OutlineArgs{Path: "src/app.ts"})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"3 interface Options", "8 type Mode", "10 enum Color", "14 class App",
		"16 method constructor in App", "19 method start in App", "24 method make in App", "25 method size in App",
		"28 func main", "32 func handler", "36 func gen",
	}, entries(r))

	put(t, root, "lib/util.js", "module.exports = {};\nclass Util {\n  run() {\n    while (true) { break; }\n  }\n}\nfunction helper() {}\nexport const VERSION = '1';\n")
	r, err = tr.Outline(bg, OutlineArgs{Path: "lib/util.js"})
	require.NoError(t, err)
	assert.Equal(t, []string{"2 class Util", "3 method run in Util", "7 func helper", "8 const VERSION"}, entries(r))
}

func TestOutlinePython(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "app.py", `"""Module doc.

def not_a_function():
"""

class Store:
    """A store."""

    def __init__(self):
        self.x = 1

    async def fetch(self, key):
        def inner():
            pass
        return inner

def main():
    pass

@decorator
def wrapped(): pass
`)
	r, err := tr.Outline(bg, OutlineArgs{Path: "app.py"})
	require.NoError(t, err)
	assert.Equal(t, []string{"6 class Store", "9 method __init__ in Store", "12 method fetch in Store", "13 func inner in Store.fetch", "17 func main", "21 func wrapped"}, entries(r))
}

func TestOutlineRust(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "src/lib.rs", `use std::fmt;

pub struct Point<'a> {
    name: &'a str,
}

pub enum Shape { Circle, Square }

pub trait Area {
    fn area(&self) -> f64;
}

impl<'a> fmt::Display for Point<'a> {
    fn fmt(&self, f: &mut fmt::Formatter) -> fmt::Result {
        let c = '{';
        write!(f, "{}", self.name)
    }
}

pub(crate) async fn run() {}

mod tests {
    fn helper() {}
}

const LIMIT: usize = 3;
`)
	r, err := tr.Outline(bg, OutlineArgs{Path: "src/lib.rs"})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"3 struct Point", "7 enum Shape", "9 trait Area", "10 method area in Area", "13 impl fmt::Display for Point",
		"14 method fmt in fmt::Display for Point", "20 func run", "22 mod tests", "23 func helper in tests", "26 const LIMIT",
	}, entries(r))
}

func TestOutlineFallsBackToTopLevelLines(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "lib/tool.rb", "require 'x'\n\nclass Tool\n  def run\n  end\nend\n\ndef helper\nend\n")
	r, err := tr.Outline(bg, OutlineArgs{Path: "lib/tool.rb"})
	require.NoError(t, err)
	assert.Equal(t, []string{"3 class Tool", "8 def helper"}, entries(r), "top-level lines only")
	assert.Contains(t, r.Text, "(by its top-level lines)")

	put(t, root, "broken.go", "package x\n\nfunc Good() {}\n\nfunc Broken( {\n")
	r, err = tr.Outline(bg, OutlineArgs{Path: "broken.go"})
	require.NoError(t, err)
	assert.Contains(t, entries(r), "3 func Good")
	assert.Contains(t, r.Text, "does not parse")
}

// A directory's outline is every file of it the work tree lists (ignored
// ones left out), no deny_read file among them, capped with a notice.
func TestOutlineOfADirectory(t *testing.T) {
	tr, root := newTree(t, Options{Files: func(context.Context) ([]string, error) {
		return []string{"a.go", "pkg/b.go", "pkg/c.py", "README.md", "secrets/key.go"}, nil
	}, DenyRead: []string{"secrets/**"}})
	put(t, root, "a.go", "package a\n\nfunc A() {}\n")
	put(t, root, "pkg/b.go", "package pkg\n\nfunc B() {}\n")
	put(t, root, "pkg/c.py", "def c():\n    pass\n")
	put(t, root, "pkg/ignored.go", "package pkg\n\nfunc Ignored() {}\n")
	put(t, root, "README.md", "# Readme\n\ntype this\n")
	put(t, root, "secrets/key.go", "package secrets\n\nfunc Key() {}\n")
	r, err := tr.Outline(bg, OutlineArgs{})
	require.NoError(t, err)
	var where []string
	for _, e := range r.Entries {
		where = append(where, e.Path+":"+e.Name)
	}
	assert.Equal(t, []string{"a.go:A", "pkg/b.go:B", "pkg/c.py:c"}, where)
	assert.NotContains(t, r.Text, "Key")
	assert.NotContains(t, r.Text, "secrets")

	r, err = tr.Outline(bg, OutlineArgs{Path: "pkg"})
	require.NoError(t, err)
	assert.Len(t, r.Entries, 2)

	_, err = tr.Outline(bg, OutlineArgs{Path: "secrets/key.go"})
	requireCode(t, err, "auth.forbidden.deny_read")
	_, err = tr.Outline(bg, OutlineArgs{Path: "nope.go"})
	requireCode(t, err, "not_found.file")
}

func TestOutlineIsCapped(t *testing.T) {
	tr, root := newTree(t, Options{})
	var b strings.Builder
	b.WriteString("package big\n\n")
	for i := 0; i < 600; i++ {
		fmt.Fprintf(&b, "func F%d() {}\n", i)
	}
	put(t, root, "big.go", b.String())
	r, err := tr.Outline(bg, OutlineArgs{Path: "big.go"})
	require.NoError(t, err)
	assert.Len(t, r.Entries, 500)
	assert.True(t, r.Truncated)
	assert.Equal(t, 600, r.Total)
	assert.Contains(t, r.Text, "500 of 600 definitions")
}

func TestStat(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a/b.txt", "hi\n")
	s, err := tr.Stat(bg, "a/b.txt")
	require.NoError(t, err)
	assert.Equal(t, StatResult{Path: "a/b.txt", Exists: true, Size: 3, Hash: Hash([]byte("hi\n"))}, s)
	d, err := tr.Stat(bg, "a")
	require.NoError(t, err)
	assert.True(t, d.Dir)
	none, err := tr.Stat(bg, "nope")
	require.NoError(t, err)
	assert.False(t, none.Exists)
	put(t, root, ".env", "X=1\n")
	_, err = tr.Stat(bg, ".env")
	requireCode(t, err, "auth.forbidden.deny_read")
}
