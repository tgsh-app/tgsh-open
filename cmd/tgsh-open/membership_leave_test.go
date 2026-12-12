package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestMembershipLeaveHelp(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"membership", "help"}, {"membership", "leave", "--help"}} {
		var out, diagnostics bytes.Buffer
		code, err := run(context.Background(), args, &out, &diagnostics)
		if code != 0 || err != nil || diagnostics.Len() != 0 {
			t.Fatalf("help %v = %d, %v, %q", args, code, err, &diagnostics)
		}
		for _, flag := range []string{"membership leave", "--expect-owner", "--peer-type channel|chat", "--peer-id", "--confirm", "--accept-no-return", "--invite-file"} {
			if !strings.Contains(out.String(), flag) {
				t.Fatalf("help %v omits %q", args, flag)
			}
		}
	}
}

func TestMembershipLeaveRejectsInvalidFlagsBeforeConnecting(t *testing.T) {
	const secret = "https://t.me/+Offline_Synthetic_Invite_01"
	for _, flags := range [][]string{
		{},
		{"--account", "test", "--peer-type", "channel", "--peer-id", "601"},
		{"--account", "test", "--expect-owner", "501", "--peer-type", "user", "--peer-id", "601"},
		{"--account", "test", "--expect-owner", "501", "--peer-type", "channel", "--peer-id", "-100601"},
		{"--account", "test", "--expect-owner", "501", "--peer-type", "channel", "--peer-id", "601", "--accept-no-return"},
		{"--peer-type", "channel", "--peer-type", "chat"},
		{"--peer-id", "601", "--peer-id", "602"},
		{"--invite", secret},
		{"--timeout", secret},
		{secret},
	} {
		var out, diagnostics bytes.Buffer
		args := append([]string{"membership", "leave"}, flags...)
		code, err := run(context.Background(), args, &out, &diagnostics)
		if code != 1 || err == nil || out.Len() != 0 || strings.Contains(diagnostics.String()+err.Error(), secret) {
			t.Fatal("invalid leave arguments were accepted or echoed")
		}
	}
}
