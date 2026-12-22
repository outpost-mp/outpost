package main

import (
	"fmt"
	"math/rand"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// myersWholeRows is the line search as it was: a full copy of the row for every edit step, no fast paths. It is
// the reference for what a normal diff must give.
func myersWholeRows(a, b []string) []diffOp {
	n, m := len(a), len(b)
	max := n + m
	if max == 0 {
		return nil
	}
	v := make([]int, 2*max+2)
	var trace [][]int
	off := max + 1
	found := false
	for d := 0; d <= max && !found; d++ {
		snap := make([]int, len(v))
		copy(snap, v)
		trace = append(trace, snap)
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
				found = true
				break
			}
		}
	}
	var ops []diffOp
	x, y := n, m
	for d := len(trace) - 1; d >= 0 && (x > 0 || y > 0); d-- {
		vv := trace[d]
		k := x - y
		var prevK int
		if k == -d || (k != d && vv[off+k-1] < vv[off+k+1]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := vv[off+prevK]
		prevY := prevX - prevK
		for x > prevX && y > prevY {
			x--
			y--
			ops = append(ops, diffOp{' ', a[x]})
		}
		if d == 0 {
			break
		}
		if x == prevX {
			y--
			ops = append(ops, diffOp{'+', b[y]})
		} else {
			x--
			ops = append(ops, diffOp{'-', a[x]})
		}
	}
	for x > 0 && y > 0 {
		x--
		y--
		ops = append(ops, diffOp{' ', a[x]})
	}
	for i, j := 0, len(ops)-1; i < j; i, j = i+1, j-1 {
		ops[i], ops[j] = ops[j], ops[i]
	}
	return ops
}

// TK-8: the edit script is the one the search gave before the fast paths and the smaller memory, line for line.
func TestMyersSameScriptAsBefore(t *testing.T) {
	r := rand.New(rand.NewSource(8))
	lines := func(n, kinds int) []string {
		var out []string
		for ; n > 0; n-- {
			out = append(out, strconv.Itoa(r.Intn(kinds))+"\n")
		}
		return out
	}
	cases := [][2][]string{
		{nil, nil}, {nil, {"a\n"}}, {{"a\n"}, nil}, {{"a\n"}, {"a\n"}}, {{"a\n", "b\n"}, {"a\n", "b"}},
		{{"c\n", "A\n", "B\n"}, {"d\n", "A\n", "B\n", "A\n", "B\n"}}, // lines repeat at the end: the search does not match the last pair
	}
	for i := 0; i < 3000; i++ {
		kinds := 2 + r.Intn(6)
		a, b := lines(r.Intn(40), kinds), lines(r.Intn(40), kinds)
		if i%3 == 0 { // an edited copy: a shared start and end, as real changes have
			b = append(append(append([]string{}, a[:len(a)/3]...), lines(r.Intn(8), kinds)...), a[len(a)/2:]...)
		}
		cases = append(cases, [2][]string{a, b})
	}
	for _, c := range cases {
		got, want := myers(c[0], c[1]), myersWholeRows(c[0], c[1])
		if len(got) != len(want) || (len(got) > 0 && !reflect.DeepEqual(got, want)) {
			t.Fatalf("a %q\nb %q\ngot  %v\nwant %v", c[0], c[1], got, want)
		}
	}
}

// TK-8: an added or deleted file of N lines cost 16*N*N bytes (3.6 GB at 15,000 lines), and so did two versions
// with few lines in common. Both stay small now, and the patch still applies.
func TestUnifiedDiffMemoryIsBounded(t *testing.T) {
	const n = 15000
	var one, other strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&one, "line %d of the first version\n", i)
		fmt.Fprintf(&other, "line %d of the second version\n", i)
	}
	var d string
	if mb := allocMB(func() { d = unifiedDiff("new.txt", "", one.String(), false, true) }); mb > 16 {
		t.Errorf("added file of %d lines: %d MB allocated", n, mb)
	}
	if !strings.HasPrefix(d, "diff --git a/new.txt b/new.txt\nnew file mode 100644\n--- /dev/null\n+++ b/new.txt\n@@ -0,0 +1,15000 @@\n+line 0 of the first version\n") ||
		strings.Count(d, "\n+line ") != n {
		t.Errorf("added file: %.160q", d)
	}
	if mb := allocMB(func() { d = unifiedDiff("gone.txt", one.String(), "", true, false) }); mb > 16 {
		t.Errorf("deleted file of %d lines: %d MB allocated", n, mb)
	}
	if !strings.Contains(d, "\n@@ -1,15000 +0,0 @@\n-line 0 of the first version\n") || strings.Count(d, "\n-line ") != n {
		t.Errorf("deleted file: %.160q", d)
	}
	// Lines added at the end of a long file: the shared start is not searched.
	if mb := allocMB(func() {
		d = unifiedDiff("f.txt", one.String(), one.String()+strings.Repeat("one more line\n", 3000), true, true)
	}); mb > 16 {
		t.Errorf("lines appended to %d: %d MB allocated", n, mb)
	}
	if !strings.Contains(d, "\n@@ -14998,3 +14998,3003 @@\n line 14997 of the first version\n") {
		t.Errorf("appended lines: %.200q", d)
	}
	// Two versions with nothing in common between a shared start and end: the search gives up after maxDiffEdits
	// steps and the part in between is shown as replaced, with the usual lines around it.
	head, tail := "package main\n\n// same start\n\n", "\n// same end\nfunc main() {}\n"
	before, after := head+one.String()+tail, head+other.String()+tail
	mb := allocMB(func() { d = unifiedDiff("f.txt", before, after, true, true) })
	if mb > 4*maxDiffEdits*maxDiffEdits>>20+16 {
		t.Errorf("rewritten file of %d lines: %d MB allocated", n, mb)
	}
	if !strings.Contains(d, "\n@@ -2,15006 +2,15006 @@\n \n // same start\n \n-line 0 of the first version\n") ||
		!strings.HasSuffix(d, "+line 14999 of the second version\n \n // same end\n func main() {}\n") {
		t.Errorf("rewritten file: %.200q ... %q", d, d[max(0, len(d)-90):])
	}
	if got := applyPatch(t, before, d); got != after {
		t.Error("the patch for the rewritten file does not give the new version")
	}
	// A change of fewer lines than the limit is still searched: the lines in common are kept.
	edited := strings.Replace(strings.Replace(before, "line 7 of", "line seven of", 1), "line 9000 of", "line nine thousand of", 1)
	d = unifiedDiff("f.txt", before, edited, true, true)
	if strings.Count(d, "\n@@ ") != 2 || strings.Count(d, "\n-") != 3 || strings.Count(d, "\n+") != 3 { // 2 lines each, and the --- +++ header
		t.Errorf("small edit of a long file: %q", d)
	}
}
