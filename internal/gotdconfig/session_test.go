package gotdconfig

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/gotd/td/crypto"
	"github.com/gotd/td/session"
)

func TestLoadExistingSessionWithoutWritingBack(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "synthetic.session.json")
	if _, err := loadSession(ctx, path); err == nil {
		t.Fatal("opened missing session")
	}
	key := crypto.Key{1, 2, 3}
	id := key.ID()
	loader := session.Loader{Storage: &session.FileStorage{Path: path}}
	if err := loader.Save(ctx, &session.Data{DC: 2, AuthKey: key[:], AuthKeyID: id[:]}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	memory, err := loadSession(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := memory.StoreSession(ctx, []byte("synthetic replacement")); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("in-memory update changed the CLI session file")
	}
	if err := loader.Save(ctx, &session.Data{DC: 2, AuthKey: key[:], AuthKeyID: []byte{1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSession(ctx, path); err == nil {
		t.Fatal("accepted corrupt session")
	}
}

func TestResolverPrecedenceAndInvalidProxy(t *testing.T) {
	if _, err := resolver("socks5://127.0.0.1:1080", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := resolver("invalid", "socks5h://user:pass@127.0.0.1:1081"); err != nil {
		t.Fatal(err)
	}
	if _, err := resolver("socks5://127.0.0.1:1080", "http://127.0.0.1:1081"); err == nil {
		t.Fatal("invalid override silently fell back to configuration")
	}
	for _, invalid := range []string{
		"socks5://127.0.0.1",
		"socks5://127.0.0.1:0",
		"socks5://127.0.0.1:65536",
		"socks5://127.0.0.1:1080?",
		"socks5://127.0.0.1:1080#",
		"socks5://synthetic-user:synthetic%zzpassword@example.invalid:1080",
	} {
		if _, err := resolver("", invalid); err == nil || bytes.Contains([]byte(err.Error()), []byte("synthetic")) {
			t.Errorf("proxy validation for %q returned %v", invalid, err)
		}
	}
}
