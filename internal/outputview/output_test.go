package outputview

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTextUnicodeAndLimits(t *testing.T) {
	for _, tc := range []struct {
		input, want string
		limit       int
		truncated   bool
	}{
		{"  Привет\n\t世界 👩‍💻  ", "Привет 世界 👩‍💻", 30, false},
		{"абвгд", "абв…", 4, true},
		{"абв", "…", 1, true},
		{"абв", "абв", 3, false},
		{"\n\t", "", 1, false},
		{strings.Repeat("界", 1001), strings.Repeat("界", 999) + "…", 1000, true},
	} {
		got := Text(tc.input, tc.limit)
		if got.Text != tc.want || got.Truncated != tc.truncated || !utf8.ValidString(got.Text) || utf8.RuneCountInString(got.Text) > tc.limit {
			t.Fatalf("Text(%q, %d) = %+v", tc.input, tc.limit, got)
		}
	}
}

func TestResultCountAndPage(t *testing.T) {
	for _, mode := range []string{"count", "keys", "compact"} {
		opts := Options{Mode: mode, Limit: 1, SnippetChars: 80}
		result := New[int](opts, Scope{Kind: "test"}, "partial")
		calls := 0
		for i := range 3 {
			result.Add(opts, func() int { calls++; return i })
		}
		if result.Total != 3 || result.Items == nil || result.SourceStatus != "partial" {
			t.Fatal(result)
		}
		if mode == "count" {
			if calls != 0 || result.Returned != 0 || result.HasMore {
				t.Fatal(result, calls)
			}
		} else if calls != 1 || result.Returned != 1 || !result.HasMore || result.Items[0] != 0 {
			t.Fatal(result, calls)
		}
	}
}

func TestOptionsBounds(t *testing.T) {
	for _, opts := range []Options{
		{Mode: "keys", Limit: 1, SnippetChars: 1},
		{Mode: "compact", Limit: 500, SnippetChars: 1000},
	} {
		if err := opts.Validate(); err != nil {
			t.Fatal("rejected boundary", opts, err)
		}
	}
	for _, opts := range []Options{
		{Mode: "other", Limit: 1, SnippetChars: 1},
		{Mode: "keys", Limit: 0, SnippetChars: 1},
		{Mode: "keys", Limit: 501, SnippetChars: 1},
		{Mode: "compact", Limit: 1, SnippetChars: 0},
		{Mode: "compact", Limit: 1, SnippetChars: 1001},
	} {
		if opts.Validate() == nil {
			t.Fatal("accepted", opts)
		}
	}
}
