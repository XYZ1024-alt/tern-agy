package acp

import (
	"fmt"
	"strings"
)

const (
	diffContextLines = 3
	maxLCSCells      = 4_000_000
)

// DiffHunk represents one structured unified diff hunk with 1-based line numbers.
type DiffHunk struct {
	OldStart int
	NewStart int
	Lines    []string
}

// DiffResult holds both structured hunks and unified diff text for a file change.
type DiffResult struct {
	Unified string
	Hunks   []DiffHunk
	Added   int
	Deleted int
}

// UnifiedDiff computes a standard unified diff and line-change counts from
// oldText and newText starting at line 1.
func UnifiedDiff(path, oldText, newText string) (diff string, added int, deleted int) {
	res := ComputeDiff(path, oldText, newText, 1)
	return res.Unified, res.Added, res.Deleted
}

// ComputeDiff computes structured diff hunks and unified diff text, rebasing
// snippet line numbers onto baseLine (1-based) when > 1.
func ComputeDiff(path, oldText, newText string, baseLine int) DiffResult {
	if baseLine < 1 {
		baseLine = 1
	}
	oldLines := splitDiffLines(oldText)
	newLines := splitDiffLines(newText)
	if len(oldLines) == len(newLines) {
		same := true
		for i := range oldLines {
			if oldLines[i] != newLines[i] {
				same = false
				break
			}
		}
		if same {
			return DiffResult{}
		}
	}

	ops := computeEditOps(oldLines, newLines)
	added, deleted := 0, 0
	for _, op := range ops {
		switch op.kind {
		case '+':
			added++
		case '-':
			deleted++
		}
	}
	if added == 0 && deleted == 0 {
		return DiffResult{}
	}

	headerPath := strings.TrimPrefix(strings.ReplaceAll(path, "\\", "/"), "/")
	if headerPath == "" {
		headerPath = "file"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n", headerPath, headerPath)

	// Group changed spans with surrounding context lines into unified hunks.
	type span struct{ start, end int }
	var changes []span
	for i, op := range ops {
		if op.kind == ' ' {
			continue
		}
		s := max(0, i-diffContextLines)
		e := min(len(ops), i+diffContextLines+1)
		if n := len(changes); n > 0 && s <= changes[n-1].end {
			changes[n-1].end = max(changes[n-1].end, e)
		} else {
			changes = append(changes, span{start: s, end: e})
		}
	}

	lineOffset := baseLine - 1
	hunks := make([]DiffHunk, 0, len(changes))
	for _, h := range changes {
		oldStart, oldCount := 0, 0
		newStart, newCount := 0, 0
		for i := h.start; i < h.end; i++ {
			op := ops[i]
			if oldStart == 0 && op.oldLine > 0 {
				oldStart = op.oldLine
			}
			if newStart == 0 && op.newLine > 0 {
				newStart = op.newLine
			}
			if op.kind != '+' {
				oldCount++
			}
			if op.kind != '-' {
				newCount++
			}
		}
		if oldStart == 0 {
			oldStart = 1
		}
		if newStart == 0 {
			newStart = 1
		}
		oldStart += lineOffset
		newStart += lineOffset

		fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@\n", oldStart, oldCount, newStart, newCount)
		hunkLines := make([]string, 0, h.end-h.start)
		for i := h.start; i < h.end; i++ {
			op := ops[i]
			line := string(op.kind) + op.text
			hunkLines = append(hunkLines, line)
			b.WriteString(line)
			b.WriteByte('\n')
		}
		hunks = append(hunks, DiffHunk{
			OldStart: oldStart,
			NewStart: newStart,
			Lines:    hunkLines,
		})
	}

	return DiffResult{
		Unified: strings.TrimRight(b.String(), "\n"),
		Hunks:   hunks,
		Added:   added,
		Deleted: deleted,
	}
}

// ResolveSnippetBaseLine determines the 1-based starting line of an edit snippet
// within fullFileContent (when available), falling back to hintLine for partial snippets.
func ResolveSnippetBaseLine(fullFileContent, oldText, newText string, hintLine int) int {
	normFile := normalizeLF(fullFileContent)
	normOld := strings.TrimSuffix(normalizeLF(oldText), "\n")
	normNew := strings.TrimSuffix(normalizeLF(newText), "\n")

	if normFile != "" {
		trimmedFile := strings.TrimSuffix(normFile, "\n")
		if (normOld != "" && normOld == trimmedFile) || (normNew != "" && normNew == trimmedFile) {
			return 1
		}
		if normOld != "" {
			if ln := findNearestOccurrenceLine(normFile, normOld, hintLine); ln > 0 {
				return ln
			}
		}
		if normNew != "" {
			if ln := findNearestOccurrenceLine(normFile, normNew, hintLine); ln > 0 {
				return ln
			}
		}
	}

	if hintLine > 1 {
		return hintLine
	}
	return 1
}

func findNearestOccurrenceLine(haystack, needle string, hintLine int) int {
	if needle == "" || haystack == "" {
		return 0
	}
	bestLine := 0
	bestDist := int(^uint(0) >> 1)
	offset := 0
	for {
		idx := strings.Index(haystack[offset:], needle)
		if idx < 0 {
			break
		}
		pos := offset + idx
		// Ensure match aligns on line boundaries when possible.
		atLineStart := pos == 0 || haystack[pos-1] == '\n'
		endPos := pos + len(needle)
		atLineEnd := endPos == len(haystack) || haystack[endPos] == '\n'
		if atLineStart && atLineEnd {
			line := 1 + strings.Count(haystack[:pos], "\n")
			if hintLine <= 0 {
				return line
			}
			dist := line - hintLine
			if dist < 0 {
				dist = -dist
			}
			if dist < bestDist {
				bestDist = dist
				bestLine = line
			}
		}
		offset = pos + 1
		if offset >= len(haystack) {
			break
		}
	}
	return bestLine
}

func normalizeLF(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

type editOp struct {
	kind    byte // ' ', '-', '+'
	text    string
	oldLine int
	newLine int
}

func splitDiffLines(s string) []string {
	if s == "" {
		return nil
	}
	s = normalizeLF(s)
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

func computeEditOps(oldLines, newLines []string) []editOp {
	// Trim common prefix and suffix first so large files with localized edits
	// stay O(changed_region^2) instead of O(file_lines^2).
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	oldEnd, newEnd := len(oldLines), len(newLines)
	for oldEnd > prefix && newEnd > prefix && oldLines[oldEnd-1] == newLines[newEnd-1] {
		oldEnd--
		newEnd--
	}

	var ops []editOp
	for i := 0; i < prefix; i++ {
		ops = append(ops, editOp{kind: ' ', text: oldLines[i], oldLine: i + 1, newLine: i + 1})
	}

	midOld := oldLines[prefix:oldEnd]
	midNew := oldLinesSlice(newLines, prefix, newEnd)
	m, n := len(midOld), len(midNew)

	if m == 0 {
		for j := 0; j < n; j++ {
			ops = append(ops, editOp{kind: '+', text: midNew[j], newLine: prefix + j + 1})
		}
	} else if n == 0 {
		for i := 0; i < m; i++ {
			ops = append(ops, editOp{kind: '-', text: midOld[i], oldLine: prefix + i + 1})
		}
	} else if m*n > maxLCSCells {
		for i := 0; i < m; i++ {
			ops = append(ops, editOp{kind: '-', text: midOld[i], oldLine: prefix + i + 1})
		}
		for j := 0; j < n; j++ {
			ops = append(ops, editOp{kind: '+', text: midNew[j], newLine: prefix + j + 1})
		}
	} else {
		cols := n + 1
		dp := make([]int, (m+1)*cols)
		for i := m - 1; i >= 0; i-- {
			for j := n - 1; j >= 0; j-- {
				if midOld[i] == midNew[j] {
					dp[i*cols+j] = dp[(i+1)*cols+(j+1)] + 1
				} else {
					dp[i*cols+j] = max(dp[(i+1)*cols+j], dp[i*cols+(j+1)])
				}
			}
		}
		i, j := 0, 0
		for i < m || j < n {
			switch {
			case i < m && j < n && midOld[i] == midNew[j]:
				ops = append(ops, editOp{kind: ' ', text: midOld[i], oldLine: prefix + i + 1, newLine: prefix + j + 1})
				i++
				j++
			case j == n || (i < m && dp[(i+1)*cols+j] >= dp[i*cols+(j+1)]):
				ops = append(ops, editOp{kind: '-', text: midOld[i], oldLine: prefix + i + 1})
				i++
			default:
				ops = append(ops, editOp{kind: '+', text: midNew[j], newLine: prefix + j + 1})
				j++
			}
		}
	}

	suffixLen := len(oldLines) - oldEnd
	for k := 0; k < suffixLen; k++ {
		ops = append(ops, editOp{
			kind:    ' ',
			text:    oldLines[oldEnd+k],
			oldLine: oldEnd + k + 1,
			newLine: newEnd + k + 1,
		})
	}
	return ops
}

func oldLinesSlice(lines []string, start, end int) []string {
	return lines[start:end]
}
