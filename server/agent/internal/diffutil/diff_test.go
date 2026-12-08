package diffutil

import (
	"strings"
	"testing"
)

func TestLooksLikeUnifiedDiff(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"git header", "--- a/x\n+++ b/x\n@@ -1,1 +1,1 @@\n-a\n+b\n", true},
		{"diff --git header", "diff --git a/x b/x\nindex 1..2\n--- a/x\n+++ b/x\n", true},
		{"bare hunk, no header", "@@ -1,2 +1,2 @@\n-a\n+b\n", false},
		{"apply_patch envelope", "*** Begin Patch\n*** Update File: x\n@@\n-a\n+b\n*** End Patch\n", false},
		{"empty", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := LooksLikeUnifiedDiff(c.in); got != c.want {
				t.Fatalf("looksLikeUnifiedDiff(%q) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}

func TestUnifiedDiffForFullContent(t *testing.T) {
	add := UnifiedDiffForFullContent("x.txt", "a\nb\n", false)
	if !strings.Contains(add, "--- /dev/null") || !strings.Contains(add, "+++ b/x.txt") {
		t.Fatalf("add diff missing headers: %q", add)
	}
	if !strings.Contains(add, "+a\n+b\n") {
		t.Fatalf("add diff missing content: %q", add)
	}
	if strings.Contains(add, "\n-a") {
		t.Fatalf("add diff should not contain removed lines: %q", add)
	}

	del := UnifiedDiffForFullContent("x.txt", "a\nb\n", true)
	if !strings.Contains(del, "--- a/x.txt") || !strings.Contains(del, "+++ /dev/null") {
		t.Fatalf("delete diff missing headers: %q", del)
	}
	if !strings.Contains(del, "-a\n-b\n") {
		t.Fatalf("delete diff missing content: %q", del)
	}

	if got := UnifiedDiffForFullContent("x.txt", "", false); got != "" {
		t.Fatalf("empty content should produce no diff, got %q", got)
	}
}

func TestLooksLikeUnifiedDiffAmbiguousContentWithoutRealHeader(t *testing.T) {
	diff := "@@ -1,3 +1,3 @@\n ctx1\n-- old\n++ new\n ctx2\n"
	if LooksLikeUnifiedDiff(diff) {
		t.Fatalf("expected false (no real file header anywhere), got true for %q", diff)
	}
}

// TestLooksLikeUnifiedDiffSkipsNoNewlineMarker specifically exercises the
// hunk-budget-tracking branch, not just the top-level true/false answer: a
// diff with a real header at the very start would return true immediately
// on line 1 regardless of whether the marker is handled correctly deeper
// inside the hunk, so that shape doesn't actually prove anything about the
// marker logic. This one has NO real header, so the only way it can come
// out false is if the no-newline marker did *not* wrongly consume hunk
// budget — if it had, the state machine would exit the hunk one line early
// and misdetect the later (still-inside-the-hunk) "--- old_amb"/
// "+++ new_amb" pair as a real file header, wrongly returning true.
func TestLooksLikeUnifiedDiffSkipsNoNewlineMarker(t *testing.T) {
	diff := "@@ -1,3 +1,3 @@\n" +
		" ctx1\n" +
		"-old_x\n" +
		noNewlineMarker + "\n" +
		"+new_x\n" +
		"--- old_amb\n" +
		"+++ new_amb\n"
	if LooksLikeUnifiedDiff(diff) {
		t.Fatalf("expected false, got true for %q", diff)
	}
}

// TestParseApplyPatchSectionsStopsAtEndPatch guards against a regression
// where "*** End Patch" was treated as a no-op continue: since the input
// typically ends with a trailing newline, strings.Split produces a final
// empty element *after* "*** End Patch" that would otherwise be appended to
// the last (Update) section's body as a spurious extra context line,
// inflating its hunk's line count beyond what its own "@@" header declared.
func TestUnifiedDiffForFullContentPreservesBlankAndWhitespaceOnlyContent(t *testing.T) {
	// A file whose entire content is a single blank line ("\n") is not the
	// same as "no content" — it must still produce a one-line diff.
	got := UnifiedDiffForFullContent("x.txt", "\n", false)
	if got == "" {
		t.Fatalf("a single blank line should still produce a diff, got empty")
	}
	if !strings.Contains(got, "@@ -1,0 +1,1 @@") {
		t.Fatalf("expected a one-line add-only hunk, got %q", got)
	}

	// Leading/trailing whitespace-only content must be preserved verbatim,
	// not trimmed away.
	got = UnifiedDiffForFullContent("x.txt", "   \n", false)
	if !strings.Contains(got, "+   \n") {
		t.Fatalf("expected whitespace-only line preserved, got %q", got)
	}
}

func TestUnifiedDiffForFullContentNoTrailingNewline(t *testing.T) {
	// Content without a trailing newline must annotate its last line with
	// the standard "\ No newline at end of file" marker, matching what
	// real git/diffy/GNU diff would emit for the same file — otherwise the
	// diff misrepresents the file as ending with a newline when it doesn't.
	got := UnifiedDiffForFullContent("x.txt", "abc", false)
	if !strings.Contains(got, "+abc\n"+noNewlineMarker+"\n") {
		t.Fatalf("expected no-newline marker after the last line, got %q", got)
	}

	// Content that *does* end with a newline must NOT get the marker.
	got = UnifiedDiffForFullContent("x.txt", "abc\n", false)
	if strings.Contains(got, noNewlineMarker) {
		t.Fatalf("did not expect a no-newline marker for a file ending in \\n, got %q", got)
	}

	// Multi-line content: the marker belongs only on the *last* line.
	got = UnifiedDiffForFullContent("x.txt", "a\nb", false)
	if !strings.Contains(got, "+a\n+b\n"+noNewlineMarker+"\n") {
		t.Fatalf("expected marker only after the last line, got %q", got)
	}
	if strings.Count(got, noNewlineMarker) != 1 {
		t.Fatalf("expected exactly one marker, got %q", got)
	}

	// The generated diff must still parse correctly as a valid unified diff
	// (i.e. the marker mustn't throw off looksLikeUnifiedDiff's own hunk
	// tracking, which has to skip it too).
	if !LooksLikeUnifiedDiff(UnifiedDiffForFullContent("x.txt", "abc", false)) {
		t.Fatalf("expected the generated diff to itself look like a valid unified diff")
	}
}

func TestUnifiedDiffFromHunks(t *testing.T) {
	got := UnifiedDiffFromHunks("x.go", []string{"@@ -1,2 +1,2 @@\n-a\n+b\n c\n"})
	if !strings.HasPrefix(got, "--- a/x.go\n+++ b/x.go\n") {
		t.Fatalf("missing header: %q", got)
	}
	if !strings.Contains(got, "-a\n+b\n c\n") {
		t.Fatalf("missing hunk body: %q", got)
	}
	if got := UnifiedDiffFromHunks("x.go", []string{"", "  "}); got != "" {
		t.Fatalf("blank hunks should produce no diff, got %q", got)
	}
}
func TestUnifiedDiffFromTexts(t *testing.T) {
	if got := UnifiedDiffFromTexts("/w/a.txt", "world", "kimi"); got != "--- a//w/a.txt\n+++ b//w/a.txt\n@@ -1,1 +1,1 @@\n-world\n+kimi\n" {
		t.Fatalf("snippet diff:\n%s", got)
	}
	var before, after []string
	for i := 1; i <= 20; i++ {
		line := "line" + strings.Repeat("x", i)
		before = append(before, line)
		if i == 2 {
			line = "changed"
		}
		if i == 18 {
			continue
		}
		after = append(after, line)
	}
	got := UnifiedDiffFromTexts("f", strings.Join(before, "\n")+"\n", strings.Join(after, "\n")+"\n")
	if strings.Count(got, "@@ -") != 2 || !strings.Contains(got, "@@ -1,5 +1,5 @@\n linex\n-linexx\n+changed\n") || !strings.Contains(got, "@@ -15,6 +15,5 @@\n") {
		t.Fatalf("multi-hunk diff:\n%s", got)
	}
	if got := UnifiedDiffFromTexts("f", "", "new\n"); got != "--- /dev/null\n+++ b/f\n@@ -1,0 +1,1 @@\n+new\n" {
		t.Fatalf("creation diff:\n%s", got)
	}
}
