package diff

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func TestUnified(t *testing.T) {
	got := Unified("a", "b", "1\n2\n3\n4\n5\n6\n", "1\n2\n3\nx\n5\n6\n7\n")
	want := "--- a\n+++ b\n@@ -1,6 +1,7 @@\n 1\n 2\n 3\n-4\n+x\n 5\n 6\n+7\n"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// The script must turn a into b and keep as many lines as possible.
func TestLineOps(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	text := func() []string {
		lines := make([]string, r.IntN(150))
		for i := range lines {
			lines[i] = string(rune('a' + r.IntN(6)))
		}
		return lines
	}
	for range 200 {
		a, b := text(), text()
		var gotA, gotB []string
		kept := 0
		for _, o := range lineOps(a, b) {
			if o.kind != '+' {
				gotA = append(gotA, o.text)
			}
			if o.kind != '-' {
				gotB = append(gotB, o.text)
			}
			if o.kind == ' ' {
				kept++
			}
		}
		if !slices.Equal(gotA, a) || !slices.Equal(gotB, b) {
			t.Fatalf("wrong script for %s and %s", strings.Join(a, ""), strings.Join(b, ""))
		}
		if want := lcs(a, b); kept != want {
			t.Fatalf("%d lines kept, want %d", kept, want)
		}
	}
}

func lcs(a, b []string) int {
	prev := make([]int, len(b)+1)
	for i := range a {
		cur := make([]int, len(b)+1)
		for j := range b {
			if a[i] == b[j] {
				cur[j+1] = prev[j] + 1
			} else {
				cur[j+1] = max(prev[j+1], cur[j])
			}
		}
		prev = cur
	}
	return prev[len(b)]
}
