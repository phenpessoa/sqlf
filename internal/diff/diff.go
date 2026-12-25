// Package diff prints a unified diff of two texts, line by line.
package diff

import (
	"fmt"
	"strings"
)

type op struct {
	kind byte // ' ', '-', '+'
	text string
}

// Unified returns a unified diff from a to b with 3 lines of context, or ""
// when they are equal.
func Unified(nameA, nameB, a, b string) string {
	if a == b {
		return ""
	}
	ops := lineOps(splitLines(a), splitLines(b))

	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n+++ %s\n", nameA, nameB)
	const ctx = 3
	for i := 0; i < len(ops); {
		if ops[i].kind == ' ' {
			i++
			continue
		}
		// Grow a hunk around this change until 2*ctx equal lines separate it from the next one.
		start := max(i-ctx, 0)
		end := i
		for end < len(ops) {
			if ops[end].kind != ' ' {
				end++
				continue
			}
			run := end
			for run < len(ops) && ops[run].kind == ' ' {
				run++
			}
			if run == len(ops) || run-end > 2*ctx {
				end = min(end+ctx, len(ops))
				break
			}
			end = run
		}
		aStart, bStart := 1, 1
		for _, o := range ops[:start] {
			if o.kind != '+' {
				aStart++
			}
			if o.kind != '-' {
				bStart++
			}
		}
		aLen, bLen := 0, 0
		for _, o := range ops[start:end] {
			if o.kind != '+' {
				aLen++
			}
			if o.kind != '-' {
				bLen++
			}
		}
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", aStart, aLen, bStart, bLen)
		for _, o := range ops[start:end] {
			out.WriteByte(o.kind)
			out.WriteString(o.text)
			out.WriteByte('\n')
		}
		i = end
	}
	return out.String()
}

func splitLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// lineOps computes an edit script with a longest-common-subsequence table.
// The table is quadratic, so it takes only one bit for each pair of lines.
func lineOps(a, b []string) []op {
	ops := make([]op, 0, max(len(a), len(b)))
	// The walk below always keeps equal lines at the start, so they need no
	// table. The same is not true for the end.
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		ops = append(ops, op{' ', a[0]})
		a, b = a[1:], b[1:]
	}
	n, m := len(a), len(b)
	words := (m + 63) / 64
	drop := make([]uint64, n*words) // whether to drop a[i] rather than add b[j]
	// These hold the length of the longest common subsequence of a[i:] and
	// b[j:], for one i each.
	row, below := make([]int32, m+1), make([]int32, m+1)
	// Lines are compared for every pair, so number them.
	ids := make(map[string]int32, n+m)
	number := func(lines []string) []int32 {
		out := make([]int32, len(lines))
		for i, l := range lines {
			id, ok := ids[l]
			if !ok {
				id = int32(len(ids))
				ids[l] = id
			}
			out[i] = id
		}
		return out
	}
	idA, idB := number(a), number(b)
	for i := n - 1; i >= 0; i-- {
		row, below = below, row
		bits := drop[i*words : (i+1)*words]
		for j := m - 1; j >= 0; j-- {
			if idA[i] == idB[j] {
				row[j] = below[j+1] + 1
				continue
			}
			row[j] = max(below[j], row[j+1])
			if below[j] >= row[j+1] {
				bits[j/64] |= 1 << (j % 64)
			}
		}
	}
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			ops = append(ops, op{' ', a[i]})
			i++
			j++
		case drop[i*words+j/64]&(1<<(j%64)) != 0:
			ops = append(ops, op{'-', a[i]})
			i++
		default:
			ops = append(ops, op{'+', b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, op{'-', a[i]})
	}
	for ; j < m; j++ {
		ops = append(ops, op{'+', b[j]})
	}
	return ops
}
