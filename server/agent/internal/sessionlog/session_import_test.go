package sessionlog

import (
	"testing"
)

func TestStripPlatformContext(t *testing.T) {
	cases := map[string]string{
		"[Platform Context]\nctx\n[User Message]\nhello":        "hello",
		"[NexBox Platform Context]\nctx\n[User Message]\nhello": "hello",
		"[BeeHub Platform Context]\nx\n[User Message]\nhello":   "hello",
		"[Project: a | ID: 1 | Dir: /d]\n\n[User Message]\nhi":  "hi",
		"[User Message]\nSummarize this":                        "Summarize this",
		"plain prompt":                                          "plain prompt",
		"mentions [User Message]\n in the middle":               "mentions [User Message]\n in the middle",
	}
	for in, want := range cases {
		if got := StripPlatformContext(in); got != want {
			t.Errorf("stripPlatformContext(%q) = %q, want %q", in, got, want)
		}
	}
}
