package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestMessagesSendHelp(t *testing.T) {
	var out, diagnostics bytes.Buffer
	code, err := run(t.Context(), []string{"messages", "send", "--help"}, &out, &diagnostics)
	if code != 0 || err != nil || diagnostics.Len() != 0 {
		t.Fatalf("code=%d error=%v diagnostics=%q", code, err, diagnostics.String())
	}
	for _, description := range []string{"< TEXT_FILE", "--confirm SHA256", "--cancel", "Saved Messages", "one text only"} {
		if !strings.Contains(out.String(), description) {
			t.Errorf("help lacks %q", description)
		}
	}
}

func TestMessagesSendRejectsInvalidArgumentsBeforeSessionRead(t *testing.T) {
	for _, extra := range []string{
		"--account=", "--expect-owner=", "--peer-type=chat", "--peer-id=-1",
		"--plan=", "--confirm=", "--confirm=invalid", "--timeout=0s", "text",
	} {
		t.Run(extra, func(t *testing.T) {
			var out bytes.Buffer
			args := []string{"--account=sample", "--expect-owner=101", "--peer-type=user",
				"--peer-id=101", "--plan=unused", extra}
			code, err := runMessagesSend(t.Context(), args, strings.NewReader("sample text"), &out)
			if code != 1 || err == nil || out.Len() != 0 {
				t.Fatalf("code=%d error=%v out=%q", code, err, out.String())
			}
		})
	}
}
