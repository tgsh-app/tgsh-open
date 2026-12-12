package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestFolderEditHelp(t *testing.T) {
	var out, diagnostics bytes.Buffer
	code, err := run(t.Context(), []string{"folders", "edit", "--help"}, &out, &diagnostics)
	if code != 0 || err != nil || diagnostics.Len() != 0 {
		t.Fatalf("help failed: %d, %v, %s", code, err, &diagnostics)
	}
	for _, term := range []string{"--expect-owner", "--peer-type", "--folder", "--confirm", "--from-plan", "--after-plan"} {
		if !strings.Contains(out.String(), term) {
			t.Errorf("help omits %s", term)
		}
	}
}

func TestFolderEditInvalidFlags(t *testing.T) {
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"--action", "include"}, "--account"},
		{[]string{"--account", "test"}, "--expect-owner"},
		{[]string{"--account", "test", "--expect-owner", "1", "--folder", "2"}, "--peer-type"},
		{[]string{"--confirm="}, "invalid folder edit flags"},
		{[]string{"--proxy", "socks5://example.invalid", "--unexpected"}, "invalid folder edit flags"},
	} {
		var out, diagnostics bytes.Buffer
		args := append([]string{"folders", "edit"}, test.args...)
		code, err := run(t.Context(), args, &out, &diagnostics)
		if code != 1 || err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "example.invalid") ||
			out.Len() != 0 || diagnostics.Len() != 0 {
			t.Fatalf("expected a controlled validation error about %s, got %d, %v", test.want, code, err)
		}
	}
}
