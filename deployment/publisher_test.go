package deployment

// Root-level test (justified): exercises publisherKeyOf and serverKnows — through the exported API they read the
// person's real keyring, which a test must not touch.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"webtyp.com/crypto/asym"
	"webtyp.com/deploy"
	"webtyp.com/gorelease"
	"webtyp.com/keyring"
	"webtyp.com/selfupdate"
)

// memory is a credential store that lasts as long as the test.
type memory map[string]string

func (m memory) Set(_, user, value string) error { m[user] = value; return nil }
func (m memory) Get(_, user string) (string, error) {
	if v, ok := m[user]; ok {
		return v, nil
	}
	return "", keyring.ErrNotFound
}
func (m memory) Delete(_, user string) error { delete(m, user); return nil }
func (m memory) DeleteAll(string) error      { clear(m); return nil }

func TestPublisherKey_IsMadeOnceAndSigns(t *testing.T) {
	store := memory{}
	kr := keyring.OpenKeyring("test", store)
	first, err := publisherKeyOf(kr)
	if err != nil {
		t.Fatal(err)
	}
	again, err := publisherKeyOf(kr)
	if err != nil || string(again.private) != string(first.private) || again.public != first.public {
		t.Fatalf("a second key was made: %v", err)
	}
	signature, err := asym.Sign([]byte("v1.0.0"), first.private)
	if err != nil {
		t.Fatal(err)
	}
	public, err := selfupdate.DecodePublicKey([]byte(first.public))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := asym.Verify([]byte("v1.0.0"), signature, public); err != nil || !ok {
		t.Fatalf("the two halves are not one key: %v", err)
	}
	store[KeyPublisher] = "damaged"
	if _, err := publisherKeyOf(kr); err != ErrPublisherKey {
		t.Fatalf("got %v", err)
	}
}

// The server is asked at its local address, with the user of SERVER_SSH; only a silent answer is «ready».
func TestServerKnows_AsksAtTheAddressOfTheMode(t *testing.T) {
	dir, bin := t.TempDir(), t.TempDir()
	if err := deploy.Write(dir, deploy.Plan{Name: "shop", Domain: "app.example.com", Target: selfupdate.Server, CI: gorelease.Actions}); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{
		filepath.Join(dir, ".env"):           "SERVER_SSH=deploy@shop-server\nLAN_ADDRESS=203.0.113.9\n",
		filepath.Join(dir, ".git", "config"): "[core]\n\trepositoryformatversion = 0\n[remote \"origin\"]\n\turl = git@github.com:acme/shop.git\n",
		filepath.Join(dir, ".git", "HEAD"):   "ref: refs/heads/main\n",
		filepath.Join(bin, "ssh"):            "#!/bin/sh\necho \"$@\" >> " + bin + "/asked\ncat " + bin + "/answer\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(dir, ".git", d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	key, err := publisherKeyOf(keyring.OpenKeyring("test", memory{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		mode    Mode
		answer  string
		address string
		want    bool
	}{
		{modes[0], "", "deploy@203.0.113.9", true},
		{modes[0], "selfupdate-check: this computer may not send versions\n", "deploy@203.0.113.9", false},
		{modes[1], "", "deploy@shop-server", true},
	} {
		os.Remove(filepath.Join(bin, "asked"))
		if err := os.WriteFile(filepath.Join(bin, "answer"), []byte(c.answer), 0o644); err != nil {
			t.Fatal(err)
		}
		got := serverKnows(dir, c.mode, key.public)
		asked, _ := os.ReadFile(filepath.Join(bin, "asked"))
		if got != c.want || !strings.Contains(string(asked), c.address) || !strings.Contains(string(asked), key.public) {
			t.Errorf("%s answered %q: %v, asked %s", c.mode.Name, c.answer, got, asked)
		}
	}
}
