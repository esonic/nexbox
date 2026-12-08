package diffutil

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/sergi/go-diff/diffmatchpatch"
)

// This file centralizes unified-diff (git-style ---/+++/@@) production and
// normalization so every agent backend (pi, codex, claude) can hand the
// frontend the same shape for a single-file change: a standard unified diff
// string that web/src/lib/diff-parser.ts / DiffPreview.tsx can parse just
// like a git diff.

var hunkHeaderRe = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// LooksLikeUnifiedDiff reports whether raw already has a real git-style
// unified diff file header ("--- a/..." immediately followed by
// "+++ b/..."), so callers can pass it straight through unmodified.
//
// This walks the text as a small state machine rather than pattern-matching
// each line in isolation: a removed/added *content* line can itself look
// exactly like a "--- "/"+++ " header pair (e.g. changing "-- old" to
// "++ new" renders as the two consecutive diff lines "--- old"/"+++ new"),
// so a header is only recognized outside any hunk — tracked via each
// hunk's own "@@ -a,b +c,d @@" declared old/new line counts, which is the
// only structurally reliable signal available. It also intentionally does
// NOT match on a bare "@@" alone: codex's apply_patch envelope also uses
// "@@" as a hunk/context marker but has no file header at all, so a
// "@@"-only heuristic would wrongly accept it and skip the header-wrapping
// normalizeApplyPatchDiff() needs to do below.
func LooksLikeUnifiedDiff(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "diff --git") {
		return true
	}
	lines := strings.Split(trimmed, "\n")
	oldRemaining, newRemaining := 0, 0
	inHunk := func() bool { return oldRemaining > 0 || newRemaining > 0 }
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if !inHunk() {
			if strings.HasPrefix(line, "--- ") && i+1 < len(lines) && strings.HasPrefix(lines[i+1], "+++ ") {
				return true
			}
			if m := hunkHeaderRe.FindStringSubmatch(line); m != nil {
				oldRemaining, newRemaining = hunkCounts(m)
			}
			continue
		}
		if line == noNewlineMarker {
			// Annotates the *previous* line's missing trailing newline; it is
			// not itself a diff line and must not consume any of the hunk's
			// declared old/new line budget.
			continue
		}
		switch {
		case strings.HasPrefix(line, "+"):
			newRemaining--
		case strings.HasPrefix(line, "-"):
			oldRemaining--
		default:
			oldRemaining--
			newRemaining--
		}
	}
	return false
}

// noNewlineMarker is the unified-diff convention for "the preceding line has
// no trailing newline in the file" (git, diffy, GNU diff all emit this
// verbatim). It must be recognized and skipped — without being counted
// against a hunk's declared line totals — by every state machine in this
// file that walks hunk bodies.
const noNewlineMarker = `\ No newline at end of file`

// hunkCounts parses the optional old/new line-count groups from a
// "@@ -a,b +c,d @@" match (b/d default to 1 when omitted, matching the
// unified diff spec for single-line hunks).
func hunkCounts(m []string) (oldCount, newCount int) {
	oldCount, newCount = 1, 1
	if m[2] != "" {
		if n, err := strconv.Atoi(m[2]); err == nil {
			oldCount = n
		}
	}
	if m[4] != "" {
		if n, err := strconv.Atoi(m[4]); err == nil {
			newCount = n
		}
	}
	return oldCount, newCount
}

// UnifiedDiffFromHunks assembles a standard unified diff from pre-rendered
// hunk bodies (each already starting with "@@ ... @@\n" and containing
// +/-/space-prefixed lines), as delivered whole by Claude Code's
// structuredPatch or Codex's native FileUpdateChange.diff.
func UnifiedDiffFromHunks(path string, hunks []string) string {
	nonEmpty := hunks[:0:0]
	for _, h := range hunks {
		if strings.TrimSpace(h) != "" {
			nonEmpty = append(nonEmpty, h)
		}
	}
	if len(nonEmpty) == 0 {
		return ""
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", path, path)
	for _, h := range nonEmpty {
		if !strings.HasSuffix(h, "\n") {
			h += "\n"
		}
		out.WriteString(h)
	}
	return out.String()
}

// unifiedDiffForFullContent wraps a file's full content (no "before" to
// diff against) as an add- or delete-only unified diff: every line
// prefixed "+" (add) or "-" (delete), with /dev/null on the missing side.
// Used for Add/Delete file changes, where there is nothing to hunk-diff.
func UnifiedDiffForFullContent(path, content string, isDelete bool) string {
	// Distinguish "no content at all" (nothing to diff) from "content is a
	// single blank line" (content == "\n", a real one-line file) — checking
	// emptiness *before* trimming the trailing newline, rather than after,
	// keeps the latter from being mistaken for the former and silently
	// dropped.
	if content == "" {
		return ""
	}
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	sign := "+"
	oldHeader, newHeader := "/dev/null", "b/"+path
	oldCount, newCount := 0, len(lines)
	if isDelete {
		sign = "-"
		oldHeader, newHeader = "a/"+path, "/dev/null"
		oldCount, newCount = len(lines), 0
	}
	var body strings.Builder
	for i, l := range lines {
		body.WriteString(sign)
		body.WriteString(l)
		body.WriteString("\n")
		if i == len(lines)-1 && !strings.HasSuffix(content, "\n") {
			// Preserve "this file has no trailing newline" fidelity, matching
			// what real git/diffy/GNU diff output for the same file would
			// look like — otherwise every full-content add/delete diff looks
			// like the file ends with a newline even when it doesn't.
			body.WriteString(noNewlineMarker)
			body.WriteString("\n")
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n+++ %s\n@@ -1,%d +1,%d @@\n%s", oldHeader, newHeader, oldCount, newCount, body.String())
	return out.String()
}

// UnifiedDiffFromTexts line-diffs a before/after pair into a unified diff
// with three context lines. Callers that only have the replaced snippet (not
// the whole file) get hunk headers numbered from the snippet's first line —
// sufficient for a visual preview, not for `git apply`.
func UnifiedDiffFromTexts(path, oldText, newText string) string {
	if oldText == newText {
		return ""
	}
	if oldText == "" {
		return UnifiedDiffForFullContent(path, newText, false)
	}
	dmp := diffmatchpatch.New()
	oldChars, newChars, lineArray := dmp.DiffLinesToChars(oldText, newText)
	diffs := dmp.DiffCharsToLines(dmp.DiffMain(oldChars, newChars, false), lineArray)

	type diffLine struct {
		sign byte
		text string
	}
	var lines []diffLine
	for _, d := range diffs {
		sign := byte(' ')
		switch d.Type {
		case diffmatchpatch.DiffDelete:
			sign = '-'
		case diffmatchpatch.DiffInsert:
			sign = '+'
		}
		for _, text := range strings.SplitAfter(d.Text, "\n") {
			if text != "" {
				lines = append(lines, diffLine{sign, strings.TrimSuffix(text, "\n")})
			}
		}
	}
	// oldBefore[i]/newBefore[i] count the old/new lines preceding lines[i].
	oldBefore := make([]int, len(lines)+1)
	newBefore := make([]int, len(lines)+1)
	for i, l := range lines {
		oldBefore[i+1], newBefore[i+1] = oldBefore[i], newBefore[i]
		if l.sign != '+' {
			oldBefore[i+1]++
		}
		if l.sign != '-' {
			newBefore[i+1]++
		}
	}

	const context = 3
	var hunks []string
	for i := 0; i < len(lines); {
		for i < len(lines) && lines[i].sign == ' ' {
			i++
		}
		if i == len(lines) {
			break
		}
		start := max(0, i-context)
		lastChange := i
		for j := i; j < len(lines) && j-lastChange <= 2*context; j++ {
			if lines[j].sign != ' ' {
				lastChange = j
			}
		}
		end := min(len(lines), lastChange+context+1)
		oldCount := oldBefore[end] - oldBefore[start]
		newCount := newBefore[end] - newBefore[start]
		oldStart, newStart := oldBefore[start]+1, newBefore[start]+1
		if oldCount == 0 {
			oldStart--
		}
		if newCount == 0 {
			newStart--
		}
		var body strings.Builder
		fmt.Fprintf(&body, "@@ -%d,%d +%d,%d @@\n", oldStart, oldCount, newStart, newCount)
		for _, l := range lines[start:end] {
			body.WriteByte(l.sign)
			body.WriteString(l.text)
			body.WriteByte('\n')
		}
		hunks = append(hunks, body.String())
		i = end
	}
	return UnifiedDiffFromHunks(path, hunks)
}
