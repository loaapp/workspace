package files

import (
	"bytes"
	"fmt"
	"strings"
)

const (
	// diffContext is the lines of context around a hunk.
	diffContext = 3
	// diffMaxD bounds the Myers search: past it the changed middle is
	// written as one replacement, still a correct diff, just not a minimal
	// one.
	diffMaxD = 2000
)

// Diff is the unified diff of two contents of path (`--- a/<path>`,
// `+++ b/<path>`, hunks with three lines of context), a line-based Myers
// diff; nil before is a new file (`--- /dev/null`), nil after a removed
// one. "" when they are the same.
func Diff(path string, before, after []byte) string {
	if before != nil && after != nil && bytes.Equal(before, after) {
		return ""
	}
	a, b := rawLines(before), rawLines(after)
	ops := diffOps(a, b)
	var out strings.Builder
	from, to := "a/"+path, "b/"+path
	if before == nil {
		from = "/dev/null"
	}
	if after == nil {
		to = "/dev/null"
	}
	fmt.Fprintf(&out, "--- %s\n+++ %s\n", from, to)
	writeHunks(&out, ops)
	return out.String()
}

// rawLines splits content into lines that keep their "\n" (the last may
// have none).
func rawLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	s := string(b)
	var out []string
	for len(s) > 0 {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			out = append(out, s)
			break
		}
		out = append(out, s[:i+1])
		s = s[i+1:]
	}
	return out
}

// diffOp is one line of the edit script: ' ' kept, '-' removed, '+' added;
// ai and bi are the lines of a and b consumed before it.
type diffOp struct {
	kind   byte
	text   string
	ai, bi int
}

func diffOps(a, b []string) []diffOp {
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	ma, mb := a[pre:len(a)-suf], b[pre:len(b)-suf]
	kinds, ok := myers(ma, mb)
	if !ok {
		kinds = nil
		for range ma {
			kinds = append(kinds, '-')
		}
		for range mb {
			kinds = append(kinds, '+')
		}
	}
	var ops []diffOp
	ai, bi := 0, 0
	emit := func(k byte) {
		switch k {
		case ' ':
			ops = append(ops, diffOp{' ', a[ai], ai, bi})
			ai++
			bi++
		case '-':
			ops = append(ops, diffOp{'-', a[ai], ai, bi})
			ai++
		case '+':
			ops = append(ops, diffOp{'+', b[bi], ai, bi})
			bi++
		}
	}
	for range pre {
		emit(' ')
	}
	for _, k := range kinds {
		emit(k)
	}
	for range suf {
		emit(' ')
	}
	return ops
}

// myers is the shortest edit script from a to b, as op kinds in order;
// false past diffMaxD.
func myers(a, b []string) ([]byte, bool) {
	n, m := len(a), len(b)
	if n == 0 || m == 0 {
		var out []byte
		for range a {
			out = append(out, '-')
		}
		for range b {
			out = append(out, '+')
		}
		return out, true
	}
	max := n + m
	off := max + 1
	v := make([]int, 2*max+3)
	// trace[d] is v's window [-(d-1), d-1] as it stood before step d.
	var trace [][]int
	for d := 0; d <= max; d++ {
		if d > diffMaxD {
			return nil, false
		}
		if d > 0 {
			trace = append(trace, append([]int(nil), v[off-(d-1):off+d]...))
		} else {
			trace = append(trace, nil)
		}
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[off+k-1] < v[off+k+1]) {
				x = v[off+k+1]
			} else {
				x = v[off+k-1] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			v[off+k] = x
			if x >= n && y >= m {
				return backtrack(trace, d, n, m), true
			}
		}
	}
	return nil, false
}

func backtrack(trace [][]int, D, n, m int) []byte {
	var rev []byte
	x, y := n, m
	for d := D; d > 0; d-- {
		w := trace[d]
		get := func(k int) int { return w[k+d-1] }
		k := x - y
		var pk int
		if k == -d || (k != d && get(k-1) < get(k+1)) {
			pk = k + 1
		} else {
			pk = k - 1
		}
		px := get(pk)
		py := px - pk
		for x > px && y > py {
			rev = append(rev, ' ')
			x--
			y--
		}
		if x == px {
			rev = append(rev, '+')
		} else {
			rev = append(rev, '-')
		}
		x, y = px, py
	}
	for x > 0 && y > 0 {
		rev = append(rev, ' ')
		x--
		y--
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev
}

// writeHunks writes the ops' hunks: each change with three lines of
// context, hunks whose context would touch merged.
func writeHunks(out *strings.Builder, ops []diffOp) {
	for i := 0; i < len(ops); {
		if ops[i].kind == ' ' {
			i++
			continue
		}
		start := max(0, i-diffContext)
		end := i // one past the last change in the hunk
		for j := i; j < len(ops); j++ {
			if ops[j].kind != ' ' {
				end = j + 1
				continue
			}
			if j-end >= 2*diffContext {
				break
			}
		}
		stop := min(len(ops), end+diffContext)
		writeHunk(out, ops[start:stop])
		i = stop
	}
}

func writeHunk(out *strings.Builder, h []diffOp) {
	ac, bc := 0, 0
	for _, o := range h {
		if o.kind != '+' {
			ac++
		}
		if o.kind != '-' {
			bc++
		}
	}
	as, bs := h[0].ai+1, h[0].bi+1
	if ac == 0 {
		as--
	}
	if bc == 0 {
		bs--
	}
	fmt.Fprintf(out, "@@ -%d,%d +%d,%d @@\n", as, ac, bs, bc)
	for _, o := range h {
		out.WriteByte(o.kind)
		out.WriteString(strings.TrimSuffix(o.text, "\n"))
		out.WriteByte('\n')
		if !strings.HasSuffix(o.text, "\n") {
			out.WriteString("\\ No newline at end of file\n")
		}
	}
}
