package nag

import (
	"os"
	"path/filepath"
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
