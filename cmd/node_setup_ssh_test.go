package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupSSHInstallsOnceOnlyOnSelectedNode(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", home+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(home, "hostname"), []byte("#!/bin/sh\nprintf '%s\\n' \"$TEST_SHORT_HOST\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	key := "ssh-ed25519 dGVzdC1wdWJsaWMta2V5 pvecli"
	script := setupSSHInstallScript("pve", key)
	path := filepath.Join(home, ".ssh", "authorized_keys")
	t.Setenv("TEST_SHORT_HOST", "other")
	if err := exec.Command("sh", "-c", script).Run(); err == nil {
		t.Fatal("le mauvais nœud doit refuser la clé")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("écriture sur le mauvais nœud : %v", err)
	}
	t.Setenv("TEST_SHORT_HOST", "pve")
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	previous := "ssh-ed25519 b3RoZXI= prior\n# " + key
	if err := os.WriteFile(path, []byte(previous), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if out, err := exec.Command("sh", "-c", script).CombinedOutput(); err != nil {
			t.Fatalf("autorisation SSH : %v %s", err, out)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(got)) != previous+"\n"+key {
		t.Fatalf("clés autorisées : %q (%v)", got, err)
	}
}
