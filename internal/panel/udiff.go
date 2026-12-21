package panel

import (
	"fmt"
	"strings"
)

// unifiedDiff writes one file's change in the format git apply and patch
// read, with three lines of context.
func unifiedDiff(path, before, after string, created bool) string {
	if before == after && !created {
		return ""
	}
	a, b := diffLines(before), diffLines(after)
	var out strings.Builder
	from := "a/" + path
	if created {
		from = "/dev/null"
		fmt.Fprintf(&out, "diff --git a/%s b/%s\nnew file mode 100644\n", path, path)
	} else {
		fmt.Fprintf(&out, "diff --git a/%s b/%s\n", path, path)
	}
	fmt.Fprintf(&out, "--- %s\n+++ b/%s\n", from, path)
	ops := diffOps(a, b)
	const context = 3
	// Group the operations into hunks around the changes.
	for i := 0; i < len(ops); {
		for i < len(ops) && ops[i].kind == ' ' {
			i++
		}
		if i == len(ops) {
			break
		}
		start := max(0, i-context)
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
			if run == len(ops) || run-end > 2*context {
				end = min(run, end+context)
				break
			}
			end = run
		}
		var aStart, bStart, aLen, bLen int
		aStart, bStart = ops[start].a+1, ops[start].b+1
		var body strings.Builder
		for _, o := range ops[start:end] {
			switch o.kind {
			case ' ':
				aLen++
				bLen++
			case '-':
				aLen++
			case '+':
				bLen++
			}
			body.WriteByte(o.kind)
			body.WriteString(o.text)
			if !strings.HasSuffix(o.text, "\n") {
				body.WriteString("\n\\ No newline at end of file\n")
			}
		}
		if aLen == 0 {
			aStart--
		}
		if bLen == 0 {
			bStart--
		}
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n%s", aStart, aLen, bStart, bLen, body.String())
		i = end
	}
	return out.String()
}

type diffOp struct {
	kind byte // ' ', '-' or '+'
	text string
	a, b int // line indexes before the operation
}

func diffLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.SplitAfter(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// diffOps: common prefix and suffix, and a longest common subsequence in
// between; a middle too large for that becomes one replacement.
func diffOps(a, b []string) []diffOp {
	var ops []diffOp
	p := 0
	for p < len(a) && p < len(b) && a[p] == b[p] {
		ops = append(ops, diffOp{' ', a[p], p, p})
		p++
	}
	q := 0
	for q < len(a)-p && q < len(b)-p && a[len(a)-1-q] == b[len(b)-1-q] {
		q++
	}
	ma, mb := a[p:len(a)-q], b[p:len(b)-q]
	if len(ma)*len(mb) > 4_000_000 {
		for i, l := range ma {
			ops = append(ops, diffOp{'-', l, p + i, p})
		}
		for i, l := range mb {
			ops = append(ops, diffOp{'+', l, p + len(ma), p + i})
		}
	} else {
		n, m := len(ma), len(mb)
		lcs := make([][]int32, n+1)
		for i := range lcs {
			lcs[i] = make([]int32, m+1)
		}
		for i := n - 1; i >= 0; i-- {
			for j := m - 1; j >= 0; j-- {
				if ma[i] == mb[j] {
					lcs[i][j] = lcs[i+1][j+1] + 1
				} else {
					lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
				}
			}
		}
		i, j := 0, 0
		for i < n || j < m {
			switch {
			case i < n && j < m && ma[i] == mb[j]:
				ops = append(ops, diffOp{' ', ma[i], p + i, p + j})
				i++
				j++
			case j < m && (i == n || lcs[i][j+1] >= lcs[i+1][j]):
				ops = append(ops, diffOp{'+', mb[j], p + i, p + j})
				j++
			default:
				ops = append(ops, diffOp{'-', ma[i], p + i, p + j})
				i++
			}
		}
	}
	for k := 0; k < q; k++ {
		ia, ib := len(a)-q+k, len(b)-q+k
		ops = append(ops, diffOp{' ', a[ia], ia, ib})
	}
	return ops
}
