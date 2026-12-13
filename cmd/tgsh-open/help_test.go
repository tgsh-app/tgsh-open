package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestHelpScopes(t *testing.T) {
	t.Setenv("TG_PROXY", "socks5://synthetic-user:synthetic-secret@example.invalid:1080")
	for _, tc := range []struct {
		args       []string
		want, omit []string
	}{
		{[]string{"--help"}, []string{"Getting started", "Working offline?", "No session yet?", "For scripts", "tgsh-open --version", "tgsh-open doctor", "tgsh-open account list", "archive export --db FILE", "archive context --db FILE --observation", "archive extract --db FILE --observation"}, nil},
		{[]string{"archive", "--help"}, []string{"archive export --db FILE", "archive index-pdf", "archive search-pdf"}, []string{"tgsh-open db", "tgsh-open collect"}},
		{[]string{"archive", "search", "--help"}, []string{"--db FILE --query TEXT", "--timezone IANA", "--kind photo|document", "'Offline example'", "archived channels and groups", "pass --dialog with the owner-scoped ID"}, []string{"archive search-pdf", "archive fetch --db", "tgsh-open collect", "entire archive"}},
		{[]string{"archive", "search-pdf", "--help"}, []string{"archived channels and groups", "pass --dialog with the owner-scoped ID"}, []string{"entire archive"}},
		{[]string{"help", "archive", "search"}, []string{"--db FILE --query TEXT", "'Offline example'"}, []string{"archive search-pdf", "tgsh-open collect"}},
		{[]string{"db", "--help"}, []string{"db import", "db snapshots", "db diff"}, []string{"tgsh-open archive"}},
		{[]string{"folders", "--help"}, []string{"folders collect", "folders show", "folders edit"}, []string{"tgsh-open archive"}},
		{[]string{"messages", "--help"}, []string{"messages recent", "messages send", "messages edit"}, []string{"tgsh-open archive"}},
		{[]string{"membership", "--help"}, []string{"membership join", "membership join-invite", "membership leave"}, []string{"tgsh-open archive"}},
		{[]string{"doctor", "--help"}, []string{"--account LABEL", "--config FILE", "local reads", "tgsh-open account list", "TG_PROXY", "proxy_invalid", "account connect --online", "privacy", "ACLs are not checked", "NTFS", "telegram_owner"}, []string{"tgsh-open archive"}},
		{[]string{"account", "--help"}, []string{"Getting started", "tgsh-open account list [--config FILE]", "tgsh-open account connect --account LABEL --online", "account setup-tg --help"}, []string{"tgsh-open archive"}},
		{[]string{"account", "list", "--help"}, []string{"--config FILE", "local reads", "Telegram authorization", "tgsh-open doctor --account default"}, []string{"tgsh-open archive"}},
		{[]string{"account", "connect", "--help"}, []string{"--online [--expect-owner ID]", "local prerequisites", "online_required", "Both modes are noninteractive", "retry_after_seconds"}, []string{"tgsh-open archive"}},
		{[]string{"account", "login", "--help"}, []string{"stderr on a terminal", "Public builds require your own", "For unattended use"}, []string{"tgsh-open archive"}},
		{[]string{"account", "setup-tg", "--help"}, []string{"local dry run and works without a terminal", "--tg ABSOLUTE_PATH and --login"}, []string{"tgsh-open archive"}},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var out, diagnostics bytes.Buffer
			code, err := run(t.Context(), tc.args, &out, &diagnostics)
			if code != 0 || err != nil || diagnostics.Len() != 0 {
				t.Fatalf("help = (%d, %v), diagnostics %q", code, err, &diagnostics)
			}
			for _, text := range tc.want {
				if !strings.Contains(out.String(), text) {
					t.Errorf("missing help for %q", text)
				}
			}
			for _, text := range append(tc.omit, "synthetic-secret") {
				if strings.Contains(out.String(), text) {
					t.Errorf("unexpected help text %q", text)
				}
			}
		})
	}
}

func TestArchiveSearchErrorsPointToHelp(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "requires --db FILE and a nonempty --query"},
		{[]string{"--unknown"}, "flag provided but not defined"},
		{[]string{"--db", "history.sqlite", "--query", "example", "--kind", "other"}, "--kind must be photo or document"},
	} {
		var out, diagnostics bytes.Buffer
		args := append([]string{"archive", "search"}, tc.args...)
		code, err := run(t.Context(), args, &out, &diagnostics)
		if code != 1 || err == nil || !strings.Contains(err.Error(), tc.want) ||
			!strings.Contains(err.Error(), "tgsh-open archive search --help") || out.Len() != 0 || diagnostics.Len() != 0 {
			t.Fatalf("search %q = (%d, %v), output %q, diagnostics %q", args, code, err, &out, &diagnostics)
		}
	}
}

func TestHelpDisclosesTelegramAndAgentAccess(t *testing.T) {
	for _, topic := range []string{"", "account"} {
		var out bytes.Buffer
		code, err := writeHelp(&out, topic)
		if code != 0 || err != nil {
			t.Fatalf("help %q = (%d, %v)", topic, code, err)
		}
		for _, want := range []string{"independent project", "Telegram API", "Telegram ecosystem",
			"selected API ID", "tgsh-open (GOARCH)", "sponsored messages", "external agent",
			"https://core.telegram.org/api/terms", "https://telegram.org/tos/content-licensing"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("help %q lacks %q", topic, want)
			}
		}
	}
}
