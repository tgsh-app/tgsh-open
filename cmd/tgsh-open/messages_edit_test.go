package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestMessagesEditHelp(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"messages", "help"}, {"messages", "edit", "--help"}} {
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), args, &out, &diagnostics)
		if code != 0 || err != nil || diagnostics.Len() != 0 ||
			!strings.Contains(out.String(), "messages edit --account LABEL --expect-owner ID --peer-type user --peer-id ID --message-id ID") ||
			!strings.Contains(out.String(), "--confirm SHA256") {
			t.Fatalf("%v: code=%d error=%v out=%q diagnostics=%q", args, code, err, out.String(), diagnostics.String())
		}
	}
}

func TestMessagesEditRejectsInvalidInput(t *testing.T) {
	const valid = `{"expected_old_text":"Before","replacement_text":"After"}`
	for _, tc := range []struct {
		extra, input, want string
	}{
		{"--account=all", valid, "--account"},
		{"--expect-owner=", valid, "--expect-owner"},
		{"--peer-type=channel", valid, "--peer-type"},
		{"--peer-id=0", valid, "--peer-id"},
		{"--message-id=2147483648", valid, "--message-id"},
		{"--confirm=", valid, "confirmation"},
		{"--confirm=invalid", valid, "--confirm"},
		{"--timeout=0s", valid, "--timeout"},
		{"", `{"expected_old_text":"Before","replacement_text":"Before"}`, "different nonblank"},
		{"", valid + " {}", "one JSON object"},
	} {
		t.Run(tc.extra+tc.input, func(t *testing.T) {
			var out bytes.Buffer
			args := []string{"--account=sample", "--expect-owner=101", "--peer-type=user", "--peer-id=101",
				"--message-id=42", "--plan=" + t.TempDir() + "/edit", "--config=unused"}
			if tc.extra != "" {
				args = append(args, tc.extra)
			}
			code, err := runMessagesEdit(t.Context(), args, strings.NewReader(tc.input), &out)
			if code != 1 || err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
				t.Fatalf("code=%d error=%v out=%q", code, err, out.String())
			}
		})
	}
}
