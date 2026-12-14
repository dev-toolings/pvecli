package nag

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyIdentityRequiresTheDedicatedKey(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	mock := "#!/bin/sh\nprintf 'debug1: Server accepts key: id_ed25519 ED25519 SHA256:%s explicit\\n' \"$TEST_FINGERPRINT\" >&2\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(mock), 0o700); err != nil {
		t.Fatal(err)
	}
	ssh := SSH{Host: "pve", User: "root", Identity: "/test/id_ed25519"}
	t.Setenv("TEST_FINGERPRINT", "unrelated")
	if err := ssh.VerifyIdentity(t.Context(), "", "SHA256:dedicated"); err == nil {
		t.Fatal("la connexion avec une autre clé ne doit pas compter")
	}
	t.Setenv("TEST_FINGERPRINT", "dedicated")
	if err := ssh.VerifyIdentity(t.Context(), "", "SHA256:dedicated"); err != nil {
		t.Fatal(err)
	}
}

// The dedicated key comes on top of the operator's own keys. Only those that
// exist are passed on: OpenSSH warns about every other one, on every call.
func TestRunKeepsExistingIdentitiesOnly(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "id_rsa"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mock := "#!/bin/sh\nif [ \"$1\" = -G ]; then printf 'user root\\nidentityfile ~/.ssh/id_rsa\\nidentityfile ~/.ssh/id_ecdsa\\nidentityfile /absent/id_ed25519\\n'; exit 0; fi\necho \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(mock), 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := (SSH{Host: "pve", User: "root", Identity: "/test/dedicated"}).Run(t.Context(), "", &out, nil); err != nil {
		t.Fatal(err)
	}
	for arg, want := range map[string]bool{"-i /test/dedicated": true, "-i ~/.ssh/id_rsa": true, "id_ecdsa": false, "/absent/": false} {
		if strings.Contains(out.String(), arg) != want {
			t.Errorf("%q présent = %v, attendu %v : %s", arg, !want, want, out.String())
		}
	}
}
