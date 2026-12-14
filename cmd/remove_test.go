package cmd

import (
	"strings"
	"testing"

	"github.com/dev-toolings/pvecli/internal/config"
	"github.com/dev-toolings/pvecli/internal/testutil"
)

// point aims the CLI at a replay server, so a whole command can be exercised
// with no Proxmox node powered on (PRD §9).
func point(t *testing.T, url string) {
	t.Helper()
	t.Setenv(config.EnvEndpoint, url)
	t.Setenv(config.EnvTokenID, "automation@pve!pvectl")
	t.Setenv(config.EnvTokenSecret, "s3cr3t")
}

// The ownership guard of PVX-031. What matters is not that the command fails —
// it is WHERE it fails: in the pre-read, before a single write leaves the
// process. A guard that refuses after the DELETE would be decoration.
func TestManagedGuardRefusesBeforeAnyWrite(t *testing.T) {
	srv := testutil.New(t, "../testdata", map[string]string{
		"GET /api2/json/nodes/pve/lxc/121/status/current": "lxc-status-managed.json",
		"DELETE /api2/json/nodes/pve/lxc/121":             "upid.json",
	})
	point(t, srv.URL)

	_, _, err := run(t, "lxc", "rm", "121", "--node", "pve", "--yes")
	if err == nil {
		t.Fatal("un guest tagué « managed » ne doit pas être détruit ici")
	}
	if !strings.Contains(err.Error(), "terraform destroy") {
		t.Errorf("le refus doit renvoyer vers le propriétaire : %v", err)
	}

	for _, req := range srv.Requests {
		if strings.HasPrefix(req, "DELETE ") {
			t.Fatalf("une écriture a été émise malgré la garde : %v", srv.Requests)
		}
	}
}

// The escape hatch has to exist and has to be the only way through: an operator
// who cannot override a guard eventually works around the CLI instead.
//
// The command still ends in an error here — the replay server keeps answering
// the post-read, so the deletion cannot be proven. That is the correct outcome
// for this fixture; what this test asserts is that the DELETE was attempted.
func TestForceUnmanagedLiftsTheGuard(t *testing.T) {
	srv := testutil.New(t, "../testdata", map[string]string{
		"GET /api2/json/nodes/pve/lxc/121/status/current": "lxc-status-managed.json",
		"DELETE /api2/json/nodes/pve/lxc/121":             "upid.json",
		"GET /api2/json/nodes/pve/tasks":                  "tasks.json",
	})
	point(t, srv.URL)

	_, _, _ = run(t, "lxc", "rm", "121", "--node", "pve", "--yes", "--force-unmanaged")

	var deleted bool
	for _, req := range srv.Requests {
		if req == "DELETE /api2/json/nodes/pve/lxc/121" {
			deleted = true
		}
	}
	if !deleted {
		t.Errorf("--force-unmanaged doit laisser passer l'écriture : %v", srv.Requests)
	}
}

// A password on the command line is readable by `ps` and stays in the shell
// history. The flag therefore does not exist — and this test is what keeps a
// future --password from being added back for convenience.
func TestContainerPasswordIsNotACommandLineArgument(t *testing.T) {
	_, _, err := run(t, "lxc", "create", "120", "--password", "hunter2")
	if err == nil {
		t.Fatal("--password ne doit pas exister")
	}
	if !strings.Contains(err.Error(), "unknown flag") {
		t.Errorf("erreur inattendue : %v", err)
	}
}

// Une suppression simulée n'a rien supprimé : annoncer « détruit » sur stdout
// est un mensonge que ni l'opérateur ni un script ne peuvent détecter. Le plan,
// sur stderr, est la seule sortie honnête de ce mode.
func TestDryRunNeverClaimsARemoval(t *testing.T) {
	const stopped = `{"data":{"vmid":121,"status":"stopped","name":"web2"}}`
	for _, tc := range []struct {
		name string
		args []string
		plan string
	}{
		{"vm rm", []string{"vm", "rm", "121"}, "DELETE /nodes/pve/qemu/121"},
		{"lxc rm", []string{"lxc", "rm", "121"}, "DELETE /nodes/pve/lxc/121"},
		{"vm snapshot rm", []string{"vm", "snapshot", "rm", "121", "avant-maj"}, "DELETE /nodes/pve/qemu/121/snapshot/avant-maj"},
		{"access token rm", []string{"access", "token", "rm", "automation@pve", "jetable"}, "DELETE /access/users/automation@pve/token/jetable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, calls := roleWriteServer(t, map[string]string{
				"GET /api2/json/nodes/pve/qemu/121/status/current":         stopped,
				"GET /api2/json/nodes/pve/lxc/121/status/current":          stopped,
				"GET /api2/json/nodes/pve/qemu/121/snapshot":               `{"data":[{"name":"avant-maj"},{"name":"current"}]}`,
				"GET /api2/json/access/users/automation@pve/token/jetable": `{"data":{"privsep":1}}`,
			})
			point(t, srv.URL)

			stdout, stderr, err := run(t, append(tc.args, "--node", "pve", "--dry-run")...)
			if err != nil {
				t.Fatalf("%s --dry-run : %v", tc.name, err)
			}
			if !strings.Contains(stderr, tc.plan) {
				t.Errorf("le plan doit nommer la requête %q :\n%s", tc.plan, stderr)
			}
			if stdout != "" {
				t.Errorf("rien n'a été supprimé, stdout doit rester vide : %q", stdout)
			}
			noRoleWrite(t, calls)
		})
	}
}

// L'envers du test précédent : une vraie suppression, elle, s'annonce.
func TestRealRemovalIsAnnounced(t *testing.T) {
	srv, _ := roleWriteServer(t, map[string]string{
		"GET /api2/json/access/users/automation@pve/token/jetable": `{"data":{"privsep":1}}`,
	})
	point(t, srv.URL)

	stdout, _, err := run(t, "access", "token", "rm", "automation@pve", "jetable", "--yes")
	if err != nil {
		t.Fatalf("access token rm : %v", err)
	}
	if !strings.Contains(stdout, "« jetable » de automation@pve révoqué") {
		t.Errorf("la suppression faite doit être annoncée : %q", stdout)
	}
}
