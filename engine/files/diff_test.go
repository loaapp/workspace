package files

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDiffUnified(t *testing.T) {
	before := lines(12, func(i int) string { return fmt.Sprintf("l%d", i) })
	after := strings.Replace(before, "l6\n", "six\n", 1)
	d := Diff("p.txt", []byte(before), []byte(after))
	want := "--- a/p.txt\n+++ b/p.txt\n@@ -3,7 +3,7 @@\n l3\n l4\n l5\n-l6\n+six\n l7\n l8\n l9\n"
	assert.Equal(t, want, d)
}

func TestDiffTwoHunksAndEnds(t *testing.T) {
	before := lines(20, func(i int) string { return fmt.Sprintf("l%d", i) })
	after := strings.Replace(strings.Replace(before, "l1\n", "", 1), "l20\n", "l20\nl21\n", 1)
	d := Diff("p", []byte(before), []byte(after))
	assert.Equal(t, "--- a/p\n+++ b/p\n@@ -1,4 +1,3 @@\n-l1\n l2\n l3\n l4\n@@ -18,3 +17,4 @@\n l18\n l19\n l20\n+l21\n", d)
}

func TestDiffNewFileAndNoNewline(t *testing.T) {
	d := Diff("n.go", nil, []byte("a\nb"))
	assert.Equal(t, "--- /dev/null\n+++ b/n.go\n@@ -0,0 +1,2 @@\n+a\n+b\n\\ No newline at end of file\n", d)
	assert.Equal(t, "", Diff("same", []byte("x\n"), []byte("x\n")))
	d = Diff("e", []byte("x\n"), []byte("x"))
	assert.Equal(t, "--- a/e\n+++ b/e\n@@ -1,1 +1,1 @@\n-x\n+x\n\\ No newline at end of file\n", d)
}

func TestDiffLargeChange(t *testing.T) {
	before := lines(3000, func(i int) string { return fmt.Sprintf("a%d", i) })
	after := lines(3000, func(i int) string { return fmt.Sprintf("b%d", i) })
	d := Diff("big", []byte(before), []byte(after))
	assert.Equal(t, 3000, strings.Count(d, "\n-a"))
	assert.Equal(t, 3000, strings.Count(d, "\n+b"))
}
