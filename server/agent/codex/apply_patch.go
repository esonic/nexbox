package codex

import (
	"fmt"
	"strings"

	"github.com/esonic/nexbox/agent/internal/diffutil"
)

// normalizeApplyPatchDiff converts codex's compat-mode apply_patch textual
// envelope:
//
//	*** Begin Patch
//	*** Update File: path/to/file
//	 unchanged context line
//	-removed line
//	+added line
//	*** End Patch
//
// (also *** Add File / *** Delete File / *** Move to) into a standard
// unified diff with git-style headers, restricted to the single file at
// `path` (the tool call this diff is attached to is already one file).
// Codex's envelope carries no old/new starting line numbers, so hunk
// headers use a running count seeded at line 1 rather than the file's real
// offsets — sufficient for a visual diff preview, not for `git apply`.
// If raw already looks like a standard unified diff, it is returned
// unchanged. If nothing recognizable is found, "" is returned rather than
// surfacing raw protocol text as if it were a diff.
func normalizeApplyPatchDiff(path, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	// Check for the apply_patch envelope *before* looksLikeUnifiedDiff: the
	// envelope's own hunks use bare "@@" (no "-a,b +c,d" counts), so
	// looksLikeUnifiedDiff's hunk-tracking state machine can't recognize
	// them as hunks, which means content inside an envelope that happens to
	// contain a "--- x"/"+++ y" pair (e.g. a diff of lines that themselves
	// start with "--"/"++") would otherwise be misdetected as a real file
	// header. "*** Begin Patch" is unambiguous enough to check first and
	// unconditionally route to the apply_patch parser.
	if strings.Contains(raw, "*** Begin Patch") {
		section, sectionPath := applyPatchSectionForPath(raw, path)
		if section == nil {
			return ""
		}
		return applyPatchSectionDiff(sectionPath, *section)
	}
	if diffutil.LooksLikeUnifiedDiff(raw) {
		return raw
	}
	// Doesn't look like a patch of any recognized shape (e.g. it's the raw
	// begin/end event JSON with no diff field at all) — don't surface it as
	// if it were one.
	return ""
}

// applyPatchSectionDiff renders one applyPatchSection as a standard unified
// diff, shared by normalizeApplyPatchDiff's single-file path and
// codexPatchToolStart's multi-file path (see codex_payload_helpers.go).
func applyPatchSectionDiff(path string, section applyPatchSection) string {
	switch section.kind {
	case "add":
		return diffutil.UnifiedDiffForFullContent(path, strings.Join(section.body, "\n"), false)
	case "delete":
		return diffutil.UnifiedDiffForFullContent(path, strings.Join(section.body, "\n"), true)
	case "update":
		return unifiedDiffFromApplyPatchHunks(path, section.body)
	default:
		return ""
	}
}

type applyPatchSection struct {
	kind string // "add", "delete", "update"
	path string
	body []string // lines following the "*** ... File:" header, up to the next "*** " marker
}

// applyPatchSectionForPath splits a (possibly multi-file) apply_patch
// envelope into per-file sections and returns the one matching `path` (or,
// if path is empty/unmatched and there is exactly one file section, that
// one — the tool call this is attached to is always single-file, so an
// empty `path` means the caller couldn't resolve it from elsewhere).
func applyPatchSectionForPath(raw, path string) (*applyPatchSection, string) {
	sections := parseApplyPatchSections(raw)
	if len(sections) == 0 {
		return nil, ""
	}
	for i := range sections {
		if sections[i].path == path {
			return &sections[i], sections[i].path
		}
	}
	// Only fall back to "the one file section" when the caller couldn't
	// resolve a path at all (path == ""). If path is known and simply
	// doesn't match any section, that's a real mismatch — falling back
	// anyway would risk attaching some *other* file's diff to this one.
	if path == "" && len(sections) == 1 {
		return &sections[0], sections[0].path
	}
	return nil, ""
}

// parseApplyPatchSections splits a (possibly multi-file) apply_patch
// envelope into one section per "*** Add/Delete/Update File:" block, in
// envelope order. Used both by applyPatchSectionForPath (single-file lookup,
// for the common case) and by callers that need every file a compat-mode
// patch touched (multi-file patches — see codexPatchToolStart).
func parseApplyPatchSections(raw string) []applyPatchSection {
	lines := strings.Split(raw, "\n")
	var sections []applyPatchSection
	var cur *applyPatchSection
	flush := func() {
		if cur != nil {
			sections = append(sections, *cur)
			cur = nil
		}
	}
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "*** Begin Patch"):
			continue
		case strings.HasPrefix(line, "*** End Patch"):
			// Close out whatever section is open and stop — anything after
			// this (typically just a trailing newline from strings.Split, but
			// potentially stray trailer text) must not be appended to the
			// last section's body as a spurious extra context line.
			flush()
			return sections
		case strings.HasPrefix(line, "*** Add File:"):
			flush()
			cur = &applyPatchSection{kind: "add", path: strings.TrimSpace(strings.TrimPrefix(line, "*** Add File:"))}
		case strings.HasPrefix(line, "*** Delete File:"):
			flush()
			cur = &applyPatchSection{kind: "delete", path: strings.TrimSpace(strings.TrimPrefix(line, "*** Delete File:"))}
		case strings.HasPrefix(line, "*** Update File:"):
			flush()
			cur = &applyPatchSection{kind: "update", path: strings.TrimSpace(strings.TrimPrefix(line, "*** Update File:"))}
		case strings.HasPrefix(line, "*** Move to:"):
			// Renames aren't represented in our single-file diff shape;
			// keep the section's original path and drop the move marker.
			continue
		default:
			if cur != nil {
				// Add-file bodies use a leading "+"; strip it back to plain
				// content so unifiedDiffForFullContent can re-add it.
				if cur.kind == "add" {
					cur.body = append(cur.body, strings.TrimPrefix(line, "+"))
				} else {
					cur.body = append(cur.body, line)
				}
			}
		}
	}
	flush()
	return sections
}

// unifiedDiffFromApplyPatchHunks converts an apply_patch Update section's
// body (one or more "@@ ..." hunk markers followed by " "/"+"/"-" lines,
// possibly with unrelated free-text context after "@@") into standard
// unified-diff hunks with synthesized (non-authoritative) line numbers, and
// wraps them with a git-style file header.
func unifiedDiffFromApplyPatchHunks(path string, lines []string) string {
	type hunkLine struct {
		sign byte // ' ', '+', '-'
		text string
	}
	var hunks [][]hunkLine
	var cur []hunkLine
	flush := func() {
		if len(cur) > 0 {
			hunks = append(hunks, cur)
			cur = nil
		}
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "@@") {
			flush()
			continue
		}
		if strings.HasPrefix(line, "*** ") {
			// Apply_patch protocol markers that can appear inside an Update
			// section's body (e.g. "*** End of File") — not file content, so
			// they must not be rendered as a context line.
			continue
		}
		if line == "" {
			cur = append(cur, hunkLine{sign: ' ', text: ""})
			continue
		}
		switch line[0] {
		case '+', '-', ' ':
			cur = append(cur, hunkLine{sign: line[0], text: line[1:]})
		default:
			// A line with no recognized diff-line prefix at all is unexpected
			// in apply_patch's grammar (every real content line starts with
			// " "/"+"/"-"); rather than guessing it's context (and risking a
			// count mismatch against the hunk's declared size), drop it.
		}
	}
	flush()
	if len(hunks) == 0 {
		return ""
	}

	oldLine, newLine := 1, 1
	var body strings.Builder
	for _, hunk := range hunks {
		oldCount, newCount := 0, 0
		var hunkBody strings.Builder
		for _, hl := range hunk {
			switch hl.sign {
			case '+':
				newCount++
			case '-':
				oldCount++
			default:
				oldCount++
				newCount++
			}
			hunkBody.WriteByte(hl.sign)
			hunkBody.WriteString(hl.text)
			hunkBody.WriteString("\n")
		}
		fmt.Fprintf(&body, "@@ -%d,%d +%d,%d @@\n%s", oldLine, oldCount, newLine, newCount, hunkBody.String())
		oldLine += oldCount
		newLine += newCount
	}

	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n%s", path, path, body.String())
	return out.String()
}
