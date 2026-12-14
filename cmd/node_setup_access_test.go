package cmd

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/dev-toolings/pvecli/internal/config"
	"github.com/dev-toolings/pvecli/internal/nag"
	"github.com/dev-toolings/pvecli/internal/pve"
)

func TestNodeSetupBootstrapsAndReusesVerifiedAccess(t *testing.T) {
	const (
		password   = "test-admin-pass"
		tokenValue = "test-generated-token"
		upid       = "UPID:pve:0000790E:0010102A:6A6CD601:aptupdate::automation@pve!pvectl:"
	)
	t.Setenv(config.EnvTokenID, "")
	t.Setenv(config.EnvTokenSecret, "")
	t.Setenv(EnvLoginPassword, password)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	// Fake only the local crypto tool. TLS, API authentication and HTTP
	// request ordering still run through the production client.
	crypt := "#!/bin/sh\nwhile [ \"${1#--}\" != \"$1\" ]; do shift; done\nshift\nif [ \"$1\" = - ]; then tr A-Za-z N-ZA-Mn-za-m; else tr A-Za-z N-ZA-Mn-za-m < \"$1\"; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "systemd-creds"), []byte(crypt), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var mu sync.Mutex
	var login, created, refreshed int
	var tokenName string
	userExists, roleExists, aclGranted, rejectACL := false, false, false, true
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		const prefix = "/api2/json"
		path := strings.TrimPrefix(r.URL.Path, prefix)
		if r.Method == "POST" && path == "/access/ticket" {
			login++
			if r.FormValue("password") != password {
				t.Error("mot de passe absent du seul échange du ticket")
			}
			_, _ = fmt.Fprint(w, `{"data":{"username":"root@pam","ticket":"test-ticket","CSRFPreventionToken":"test-csrf"}}`)
			return
		}
		_, ticketErr := r.Cookie("PVEAuthCookie")
		tokenAuth := tokenName != "" && r.Header.Get("Authorization") == "PVEAPIToken="+setupUser+"!"+tokenName+"="+tokenValue
		if ticketErr != nil && !tokenAuth {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != "GET" && r.FormValue("password") != "" {
			t.Error("mot de passe réutilisé après le ticket")
		}
		switch r.Method + " " + path {
		case "GET /nodes":
			_, _ = fmt.Fprint(w, `{"data":[{"node":"pve"}]}`)
		case "GET /nodes/pve/status":
			_, _ = fmt.Fprint(w, `{"data":{"pveversion":"pve-manager/9.3.1"}}`)
		case "GET /access/roles":
			if roleExists {
				_, _ = fmt.Fprint(w, `{"data":[{"roleid":"NodeSetupAPT","privs":"Sys.Audit,Sys.Modify"}]}`)
			} else {
				_, _ = fmt.Fprint(w, `{"data":[]}`)
			}
		case "POST /access/roles":
			if r.FormValue("privs") != "Sys.Audit,Sys.Modify" {
				t.Error("le rôle dépasse les privilèges APT")
			}
			roleExists = true
			_, _ = fmt.Fprint(w, `{"data":null}`)
		case "GET /access/users/" + setupUser:
			if !userExists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = fmt.Fprint(w, `{"data":{}}`)
		case "POST /access/users":
			userExists = true
			_, _ = fmt.Fprint(w, `{"data":null}`)
		case "GET /access/users/" + setupUser + "/token":
			if tokenName != "" {
				_, _ = fmt.Fprintf(w, `{"data":[{"tokenid":%q,"privsep":1}]}`, tokenName)
			} else {
				_, _ = fmt.Fprint(w, `{"data":[]}`)
			}
		case "PUT /access/acl":
			if r.FormValue("path") == "/" {
				t.Error("l'amorçage ne doit pas accorder une ACL globale")
			}
			if r.FormValue("roles") == setupRole && r.FormValue("tokens") != "" {
				if rejectACL {
					rejectACL = false
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				aclGranted = true
			}
			_, _ = fmt.Fprint(w, `{"data":null}`)
		case "GET /access/permissions":
			if aclGranted {
				_, _ = fmt.Fprint(w, `{"data":{"/nodes/pve":{"Sys.Modify":0}}}`)
			} else {
				_, _ = fmt.Fprint(w, `{"data":{}}`)
			}
		case "GET /nodes/pve/apt/repositories":
			_, _ = fmt.Fprint(w, `{"data":{"digest":"config"}}`)
		case "GET /nodes/pve/storage", "GET /nodes/pve/apt/versions", "GET /nodes/pve/apt/update":
			_, _ = fmt.Fprint(w, `{"data":[]}`)
		case "POST /nodes/pve/apt/update":
			if !tokenAuth || !aclGranted {
				t.Error("APT exécuté sans le jeton et son ACL")
			}
			refreshed++
			_, _ = fmt.Fprintf(w, `{"data":%q}`, upid)
		case "GET /nodes/pve/tasks/" + upid + "/status":
			_, _ = fmt.Fprint(w, `{"data":{"status":"stopped","exitstatus":"OK"}}`)
		default:
			const tokens = "/access/users/" + setupUser + "/token/"
			if r.Method != "POST" || !strings.HasPrefix(path, tokens) {
				http.NotFound(w, r)
				return
			}
			created++
			tokenName = strings.TrimPrefix(path, tokens)
			if r.FormValue("privsep") != "1" {
				t.Error("jeton créé sans séparation des privilèges")
			}
			_, _ = fmt.Fprintf(w, `{"data":{"full-tokenid":%q,"value":%q}}`, setupUser+"!"+tokenName, tokenValue)
		}
	}))
	t.Cleanup(srv.Close)
	args := []string{"node", "setup", "--config", path, "--endpoint", srv.URL, "--yes", "-o", "json"}
	if _, _, err := run(t, append(args, "--dry-run")...); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("configuration créée pendant l'aperçu : %v", err)
	}
	if _, _, err := run(t, append(args, "--fingerprint", strings.Repeat("0", 64))...); err == nil {
		t.Fatal("une empreinte différente doit bloquer avant le mot de passe")
	}
	args = append(args, "--fingerprint", pve.Fingerprint(srv.Certificate()))
	if out, progress, err := run(t, args...); err == nil || !strings.Contains(err.Error(), "ACL NodeSetupAPT sur /nodes/pve incomplète") ||
		strings.Contains(out+progress+err.Error(), tokenValue) {
		t.Fatalf("interruption attendue après stockage du secret : %v", err)
	}
	if out, progress, err := run(t, args...); err != nil || !strings.Contains(out, `"complete": true`) ||
		strings.Contains(out+progress, tokenValue) {
		t.Fatalf("reprise de l'amorçage échouée : %v", err)
	}
	t.Setenv(EnvLoginPassword, "")
	if _, _, err := run(t, "node", "setup", "--config", path, "--yes"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(raw), tokenValue) || strings.Contains(string(raw), password) {
		t.Fatalf("configuration locale invalide : %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if login != 2 || created != 1 || refreshed != 1 {
		t.Errorf("connexion administrative=%d, création jeton=%d, APT=%d", login, created, refreshed)
	}
}

func TestNodeSetupInstallsAndConfirmsKernelRebootOnce(t *testing.T) {
	const upid = "UPID:pve:0000790E:0010102A:6A6CD601:aptupdate::automation@pve!pvectl:"
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	identity, err := setupSSHIdentity(nag.SSH{Host: "pve.test", User: "root"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(identity), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(identity, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	material := []byte("public-test-key")
	if err := os.WriteFile(identity+".pub", []byte("ssh-ed25519 "+base64.StdEncoding.EncodeToString(material)), 0o600); err != nil {
		t.Fatal(err)
	}
	fingerprint := sha256.Sum256(material)
	t.Setenv("SETUP_TEST_FINGERPRINT", base64.RawStdEncoding.EncodeToString(fingerprint[:]))
	t.Setenv("SETUP_TEST_SSH_IDENTITY", identity)
	script := filepath.Join(dir, "ssh-script")
	t.Setenv("SETUP_TEST_SSH_SCRIPT", script)
	mockSSH := `#!/bin/sh
set -eu
case " $* " in
    *" -i $SETUP_TEST_SSH_IDENTITY "*) ;;
    *) exit 92 ;;
esac
case " $* " in
    *" -v "*)
        cat >/dev/null
        printf 'debug1: Server accepts key: test ED25519 SHA256:%s explicit\n' "$SETUP_TEST_FINGERPRINT" >&2
        ;;
    *) cat > "$SETUP_TEST_SSH_SCRIPT" ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(mockSSH), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var mu sync.Mutex
	var refresh, reboots int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, upgradedErr := os.Stat(script)
		upgraded := upgradedErr == nil
		kernel, uptime := "7.0.14-24-pve", 200
		if reboots > 0 {
			kernel, uptime = "7.0.14-31-pve", 2
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api2/json/nodes/pve/status":
			_, _ = fmt.Fprintf(w, `{"data":{"uptime":%d,"pveversion":"pve-manager/9.3.1"}}`, uptime)
		case "POST /api2/json/nodes/pve/status":
			if !upgraded || r.FormValue("command") != "reboot" {
				t.Error("redémarrage avant l'installation des paquets")
			}
			reboots++
			_, _ = fmt.Fprint(w, `{"data":null}`)
		case "GET /api2/json/nodes/pve/apt/repositories":
			_, _ = fmt.Fprint(w, `{"data":{"digest":"config"}}`)
		case "GET /api2/json/nodes/pve/storage", "GET /api2/json/nodes/pve/qemu", "GET /api2/json/nodes/pve/lxc":
			_, _ = fmt.Fprint(w, `{"data":[]}`)
		case "POST /api2/json/nodes/pve/apt/update":
			refresh++
			_, _ = fmt.Fprintf(w, `{"data":%q}`, upid)
		case "GET /api2/json/nodes/pve/tasks/" + upid + "/status":
			_, _ = fmt.Fprint(w, `{"data":{"status":"stopped","exitstatus":"OK"}}`)
		case "GET /api2/json/nodes/pve/apt/versions":
			installed := kernel
			if upgraded {
				installed = "7.0.14-31-pve"
			}
			_, _ = fmt.Fprintf(w, `{"data":[{"Package":"proxmox-ve","RunningKernel":%q},{"Package":"proxmox-kernel-%s","CurrentState":"Installed"}]}`, kernel, installed)
		case "GET /api2/json/nodes/pve/apt/update":
			if upgraded {
				_, _ = fmt.Fprint(w, `{"data":[]}`)
			} else {
				_, _ = fmt.Fprint(w, `{"data":[{"Package":"pve-manager","OldVersion":"9.2.1","Version":"9.3.1"}]}`)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	point(t, srv.URL)
	args := []string{"node", "setup", "pve", "--config", filepath.Join(dir, "config.yaml"), "--ssh-host", "pve.test", "--setup-ssh", "--upgrade", "--reboot", "--yes", "-o", "json"}
	first, _, err := run(t, args...)
	if err != nil || !strings.Contains(first, `"rebooted": true`) || !strings.Contains(first, `"complete": true`) {
		t.Fatalf("installation et redémarrage incomplets : %v, %s", err, first)
	}
	second, _, err := run(t, args...)
	if err != nil || !strings.Contains(second, `"applied": false`) {
		t.Fatalf("une configuration terminée doit rester en lecture seule : %v, %s", err, second)
	}
	if content, err := os.ReadFile(script); err != nil || !strings.Contains(string(content), "full-upgrade") ||
		!strings.Contains(string(content), `"$(hostname -s)" != 'pve'`) {
		t.Fatalf("script APT absent : %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if refresh != 1 || reboots != 1 {
		t.Errorf("APT=%d, redémarrages=%d", refresh, reboots)
	}
}
