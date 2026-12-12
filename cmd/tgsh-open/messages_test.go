package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func TestMessagesHelp(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"messages", "help"}, {"messages", "recent", "--help"}} {
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), args, &out, &diagnostics)
		if code != 0 || err != nil || diagnostics.Len() != 0 ||
			!strings.Contains(out.String(), "messages recent --account LABEL --peer-type channel|chat|user --peer-id ID --limit N") {
			t.Fatalf("%v: code=%d error=%v out=%q diagnostics=%q", args, code, err, out.String(), diagnostics.String())
		}
	}
}

func TestMessagesRecentRejectsInvalidArgumentsBeforeSessionRead(t *testing.T) {
	base := []string{"messages", "recent", "--account", "first", "--peer-type", "channel", "--peer-id", "1201", "--limit", "3"}
	for _, tc := range []struct {
		extra []string
		want  string
	}{
		{[]string{"--account="}, "--account LABEL"},
		{[]string{"--peer-type=title"}, "--peer-type"},
		{[]string{"--peer-id=-1001201"}, "--peer-id"},
		{[]string{"--peer-id=9223372036854775808"}, "--peer-id"},
		{[]string{"--limit=101"}, "--limit"},
		{[]string{"--limit=0"}, "--limit"},
		{[]string{"--expect-owner="}, "must be a positive decimal user ID"},
		{[]string{"--timeout=0s"}, "--timeout"},
		{[]string{"title"}, "accepts flags only"},
	} {
		t.Run(tc.extra[0], func(t *testing.T) {
			var out, diagnostics bytes.Buffer
			args := append(slices.Clone(base), tc.extra...)
			code, err := run(t.Context(), args, &out, &diagnostics)
			if code != 1 || err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
				t.Fatalf("code=%d error=%v out=%q diagnostics=%q", code, err, out.String(), diagnostics.String())
			}
		})
	}
}
