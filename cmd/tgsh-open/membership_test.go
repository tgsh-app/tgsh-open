package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestMembershipHelp(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"membership", "help"}, {"membership", "join", "--help"}, {"membership", "join-invite", "--help"}} {
		var out, diagnostics bytes.Buffer
		code, err := run(context.Background(), args, &out, &diagnostics)
		if code != 0 || err != nil || !strings.Contains(out.String(), "membership join --account") ||
			!strings.Contains(out.String(), "membership join-invite --account") || diagnostics.Len() != 0 {
			t.Fatalf("help %v = %d, %v, %q, %q", args, code, err, &out, &diagnostics)
		}
	}
}

func TestMembershipErrorsDoNotEchoAnInvite(t *testing.T) {
	const invite = "https://t.me/+Offline_Synthetic_Invite_01"
	for _, args := range [][]string{
		{"membership", invite},
		{"membership", "join-invite", "--timeout", invite},
		{"membership", "join-invite", invite},
		{"membership", "join-invite", "--invite=" + invite},
		{"membership", "join-invite", "--account", "test", "--expect-owner", "501", "--confirm", invite},
		{"membership", "join", "--account", "test", "--expect-owner", "501", "--username", invite},
	} {
		var out, diagnostics bytes.Buffer
		code, err := run(context.Background(), args, &out, &diagnostics)
		if code != 1 || err == nil || strings.Contains(out.String()+diagnostics.String()+err.Error(), invite) {
			t.Fatal("invalid invite argument was accepted or echoed")
		}
	}
}

func TestMembershipRejectsMultipleTargets(t *testing.T) {
	var out, diagnostics bytes.Buffer
	code, err := run(context.Background(), []string{
		"membership", "join", "--account", "test", "--expect-owner", "501",
		"--username", "first_channel", "--username", "second_channel",
	}, &out, &diagnostics)
	if code != 1 || err == nil || !strings.Contains(err.Error(), "invalid membership flags") {
		t.Fatalf("multiple targets = %d, %v", code, err)
	}
}
