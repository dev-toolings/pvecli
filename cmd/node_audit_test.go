package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func auditStates(t *testing.T, answers map[string]string) map[string]auditCheck {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("l'audit a écrit : %s %s", r.Method, r.URL.Path)
		}
		body, ok := answers[strings.TrimPrefix(r.URL.Path, "/api2/json")]
		if !ok {
			body = `[]`
		}
		_, _ = fmt.Fprintf(w, `{"data":%s}`, body)
	}))
	t.Cleanup(srv.Close)
	point(t, srv.URL)
	stdout, _, err := run(t, "node", "audit", "pve", "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	var checks []auditCheck
	if err := json.Unmarshal([]byte(stdout), &checks); err != nil {
		t.Fatal(err)
	}
	out := map[string]auditCheck{}
	for _, k := range checks {
		out[k.Check] = k
	}
	return out
}

func TestNodeAuditReportsWhatIsOpen(t *testing.T) {
	got := auditStates(t, map[string]string{
		"/access/permissions":                  `{"/":{"Sys.Audit":1,"VM.Audit":1}}`,
		"/cluster/firewall/options":            `{"enable":1}`,
		"/nodes/pve/firewall/options":          `{}`,
		"/nodes/pve/qemu":                      `[{"vmid":100,"status":"running"},{"vmid":101,"status":"stopped"}]`,
		"/nodes/pve/qemu/100/firewall/options": `{"enable":1}`,
		"/nodes/pve/qemu/100/config":           `{"net0":"virtio=AA,bridge=vmbr0,firewall=1","net1":"virtio=BB,bridge=vmbr1"}`,
		"/access/users":                        `[{"userid":"root@pam","enable":1},{"userid":"old@pve","enable":0}]`,
		"/access/tfa":                          `[{"userid":"root@pam","entries":[{"type":"recovery"}]}]`,
		"/access/users/root@pam/token":         `[{"tokenid":"full","privsep":0}]`,
		"/cluster/backup":                      `[{"id":"nuit","all":1}]`,
		"/cluster/backup-info/not-backed-up":   `[{"vmid":101,"type":"qemu"}]`,
	})
	for check, want := range map[string]string{
		"firewall datacenter": auditOK, "firewall de l'hôte": auditOK, "firewall des guests": auditAlert,
		"second facteur": auditAlert, "jetons": auditAlert, "sauvegardes": auditAlert, "SSH par mot de passe": auditUnknown,
	} {
		if got[check].State != want {
			t.Errorf("%s = %+v, attendu %s", check, got[check], want)
		}
	}
	if d := got["second facteur"].Detail; strings.Contains(d, "old@pve") {
		t.Errorf("un compte désactivé n'est pas un risque : %s", d)
	}
}

// PVE rend des listes vides, sans erreur, à un jeton sans droit. Les afficher
// « ok » serait le pire résultat possible.
func TestNodeAuditNeverCallsAnUnreadablePointOK(t *testing.T) {
	for check, k := range auditStates(t, map[string]string{"/access/permissions": `{"/":{}}`}) {
		if k.State != auditUnknown {
			t.Errorf("%s = %+v", check, k)
		}
	}
}
