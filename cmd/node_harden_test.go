package cmd

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hardenNode est un nœud factice : un « ssh » qui exécute vraiment les scripts,
// en remplaçant /etc par un dossier temporaire, et des outils PVE réduits à ce
// que les scripts leur demandent. L'état vit dans des fichiers.
type hardenNode struct {
	t   *testing.T
	dir string
}

func newHardenNode(t *testing.T) *hardenNode {
	t.Helper()
	n := &hardenNode{t, t.TempDir()}
	bin := filepath.Join(n.dir, "bin")
	for _, d := range []string{bin, filepath.Join(n.dir, "etc/pve/firewall"), filepath.Join(n.dir, "etc/ssh")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	n.write("options", `{"enable":0}`)
	n.write("etc/pve/firewall/221.fw", "[OPTIONS]\nenable: 1\n")
	n.write("etc/pve/firewall/222.fw", "[OPTIONS]\nenable: 0\n")
	tools := map[string]string{
		"ssh": `[ "$1" = -G ] && exit 0
sed "s#/etc/#$D/etc/#g" > "$D/script"; echo --- >> "$D/calls"; exec sh "$D/script"`,
		"hostname": `echo pve`,
		"id":       `echo 0`,
		"sleep":    `:`,
		"ss":       `printf 'LISTEN 0 128 0.0.0.0:22 0.0.0.0:*\nLISTEN 0 128 *:8006 *:*\nLISTEN 0 128 127.0.0.1:25 0.0.0.0:*\nLISTEN 0 128 [::]:2049 [::]:*\n'`,
		"sshd": `if [ -e "$D/etc/ssh/sshd_config.d/00-pvecli.conf" ] && [ ! -e "$D/sshd-override" ]; then v=no; r=without-password; else v=yes; r=yes; fi
printf 'port 22\npermitrootlogin %s\npasswordauthentication %s\nkbdinteractiveauthentication %s\n' $r $v $v`,
		"pvesh": `echo "pvesh $*" >> "$D/calls"
case "$1 $2" in
"get /cluster/firewall/options") cat "$D/options" ;;
"get /cluster/firewall/ipset/management") cat "$D/management" 2>/dev/null ;;
"get "*) echo '{}' ;;
"set /cluster/firewall/options") case "$*" in *"--enable 1"*) echo '{"enable":1,"policy_in":"DROP"}' > "$D/options" ;; *) echo '{"enable":0}' > "$D/options" ;; esac ;;
"create /cluster/firewall/ipset") echo '[]' > "$D/management" ;;
"create /cluster/firewall/ipset/management") echo "[{\"cidr\":\"$4\"}]" > "$D/management" ;;
esac`,
		"pve-firewall": `echo 'Status: enabled/running'`,
		"systemd-run":  `for a; do last=$a; done; printf '%s\n' "$last" > "$D/undo"; echo armed >> "$D/calls"`,
		"systemctl": `echo "systemctl $*" >> "$D/calls"
case "$1" in
is-active) [ -e "$D/undo" ] ;;
start) sh "$D/undo" ;;
stop) rm -f "$D/undo" ;;
esac`,
	}
	for name, body := range tools {
		n.write("bin/"+name, "#!/bin/sh\nD='"+n.dir+"'\n"+body+"\n")
		if err := os.Chmod(filepath.Join(bin, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", n.dir)
	return n
}

func (n *hardenNode) write(name, body string) {
	n.t.Helper()
	path := filepath.Join(n.dir, name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		n.t.Fatal(err)
	}
}

func (n *hardenNode) read(name string) string {
	raw, _ := os.ReadFile(filepath.Join(n.dir, name))
	return string(raw)
}

// serve répond à /version tant que le firewall simulé laisse passer.
func (n *hardenNode) serve(reachable func() bool) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !reachable() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, `{"data":{"version":"9.2.6"}}`)
	}))
	n.t.Cleanup(srv.Close)
	point(n.t, srv.URL)
}

func TestNodeHardenAppliesThenDisarms(t *testing.T) {
	n := newHardenNode(t)
	n.serve(func() bool { return true })
	args := []string{"node", "harden", "pve", "--allow", "10.8.0.5/24"}

	stdout, stderr, err := run(t, append(args, "--dry-run")...)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(n.read("calls"), "armed") || !strings.Contains(stdout, "systemd-run") {
		t.Fatalf("--dry-run doit montrer le script sans l'exécuter : %s", n.read("calls"))
	}
	for _, want := range []string{"10.8.0.0/24", "existante : 2049", "filtrer : 221\n"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("le plan ne dit pas %q :\n%s", want, stderr)
		}
	}

	stdout, _, err = run(t, append(args, "--yes")...)
	if err != nil {
		t.Fatal(err)
	}
	calls := n.read("calls")
	if armed, set := strings.Index(calls, "armed"), strings.Index(calls, "pvesh set"); armed < 0 || set < armed {
		t.Errorf("le retour arrière doit être armé avant le changement :\n%s", calls)
	}
	if n.read("undo") != "" {
		t.Error("le retour arrière est resté armé")
	}
	if !strings.Contains(n.read("options"), `"enable":1`) || !strings.Contains(n.read("etc/ssh/sshd_config.d/00-pvecli.conf"), "PasswordAuthentication no") {
		t.Error("le nœud n'est pas durci")
	}
	if !strings.Contains(stdout, "10.8.0.0/24") {
		t.Errorf("relecture : %s", stdout)
	}

	// Rejouer la commande ne change rien.
	n.write("calls", "")
	if _, stderr, err := run(t, append(args, "--yes")...); err != nil || !strings.Contains(stderr, "déjà durci") || strings.Contains(n.read("calls"), "armed") {
		t.Errorf("seconde exécution : %v %s", err, stderr)
	}
}

func TestNodeHardenRollsBackWhenTheAPIIsLost(t *testing.T) {
	n := newHardenNode(t)
	n.serve(func() bool { return !strings.Contains(n.read("options"), `"enable":1`) })

	_, _, err := run(t, "node", "harden", "pve", "--yes")
	if err == nil || !strings.Contains(err.Error(), "API ne répond plus") {
		t.Fatalf("erreur = %v", err)
	}
	if !strings.Contains(n.read("options"), `"enable":0`) {
		t.Error("le firewall est resté actif")
	}
	if _, err := os.Stat(filepath.Join(n.dir, "etc/ssh/sshd_config.d/00-pvecli.conf")); err == nil {
		t.Error("la configuration SSH est restée")
	}
}

// Un autre fichier sshd l'emporte : la commande échoue avant de recharger sshd
// et avant de toucher au firewall.
func TestNodeHardenStopsWhenSSHDKeepsAnotherValue(t *testing.T) {
	n := newHardenNode(t)
	n.write("sshd-override", "")
	n.serve(func() bool { return true })

	if _, _, err := run(t, "node", "harden", "pve", "--yes"); err == nil || !strings.Contains(err.Error(), "l'emporte") {
		t.Fatalf("erreur = %v", err)
	}
	if strings.Contains(n.read("calls"), "--enable 1") {
		t.Error("le firewall a été activé malgré l'échec")
	}
}

func TestNodeHardenRefusals(t *testing.T) {
	n := newHardenNode(t)
	n.serve(func() bool { return true })
	for _, bad := range []string{"0.0.0.0/0", "::/0", "10.0.0.1; reboot"} {
		if _, _, err := run(t, "node", "harden", "pve", "--yes", "--allow", bad); err == nil {
			t.Errorf("--allow %q accepté", bad)
		}
	}
	n.write("etc/pve/corosync.conf", "")
	if _, _, err := run(t, "node", "harden", "pve", "--yes"); err == nil || !strings.Contains(err.Error(), "cluster") {
		t.Errorf("cluster : %v", err)
	}
	if strings.Contains(n.read("calls"), "armed") {
		t.Error("un refus ne doit rien armer")
	}
	if _, err := parseHardenState("cluster_options={}\n"); err == nil {
		t.Error("une lecture incomplète doit être une erreur")
	}
}
