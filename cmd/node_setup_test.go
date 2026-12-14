package cmd

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dev-toolings/pvecli/internal/testutil"
)

func TestNodeSetupPreviewUsesReadOnlyRequests(t *testing.T) {
	srv := testutil.New(t, "../testdata", map[string]string{
		"GET /api2/json/nodes/pve/status":           "node-status.json",
		"GET /api2/json/nodes/pve/apt/repositories": "apt-repositories-enterprise.json",
		"GET /api2/json/nodes/pve/storage":          "storage.json",
	})
	point(t, srv.URL)

	out, plan, err := run(t, "node", "setup", "pve", "--no-subscription", "--dry-run", "--yes", "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"handle=no-subscription", "handle=ceph-squid-no-subscription", "enabled=0", "POST /nodes/pve/apt/update"} {
		if !strings.Contains(plan, value) {
			t.Errorf("plan sans %q : %s", value, plan)
		}
	}
	for _, value := range []string{`"applied": false`, `"storage": "local"`, `"storage": "local-lvm"`} {
		if !strings.Contains(out, value) {
			t.Errorf("aperçu sans %q : %s", value, out)
		}
	}
	for _, req := range srv.Requests {
		if !strings.HasPrefix(req, "GET ") {
			t.Errorf("l'aperçu a envoyé une écriture : %s", req)
		}
	}
}

func TestNodeSetupAppliesRepositoriesBeforeRefreshingAPT(t *testing.T) {
	const upid = "UPID:pve:0000790E:0010102A:6A6CD601:aptupdate::automation@pve!pvectl:"
	var mu sync.Mutex
	var sequence []string
	freeEnabled, enterpriseEnabled := false, true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /api2/json/nodes/pve/status":
			_, _ = fmt.Fprint(w, `{"data":{"pveversion":"pve-manager/9.3.1"}}`)
		case "GET /api2/json/nodes/pve/storage":
			_, _ = fmt.Fprint(w, `{"data":[]}`)
		case "GET /api2/json/nodes/pve/apt/repositories":
			free, enterprise := 0, 0
			if freeEnabled {
				free = 1
			}
			if enterpriseEnabled {
				enterprise = 1
			}
			var otherRepo string
			if freeEnabled {
				otherRepo = `{"Enabled":1,"URIs":["https://deb.debian.org/debian"]},`
			}
			_, _ = fmt.Fprintf(w, `{"data":{"digest":"version-%d%d","standard-repos":[{"handle":"no-subscription","status":%d}],"files":[{"path":"/etc/apt/sources.list.d/pve-enterprise.sources","repositories":[%s{"Enabled":%d,"URIs":["https://enterprise.proxmox.com/debian/pve"]}]}]}}`, free, enterprise, free, otherRepo, enterprise)
		case "PUT /api2/json/nodes/pve/apt/repositories":
			if r.FormValue("handle") != "no-subscription" || r.FormValue("digest") != "version-01" {
				t.Error("ajout de dépôt incorrect")
			}
			freeEnabled = true
			sequence = append(sequence, "add")
			_, _ = fmt.Fprint(w, `{"data":null}`)
		case "POST /api2/json/nodes/pve/apt/repositories":
			if !freeEnabled || r.FormValue("enabled") != "0" || r.FormValue("digest") != "version-11" || r.FormValue("index") != "1" {
				t.Error("désactivation sans dépôt public ou avec une cible obsolète")
			}
			enterpriseEnabled = false
			sequence = append(sequence, "disable")
			_, _ = fmt.Fprint(w, `{"data":null}`)
		case "POST /api2/json/nodes/pve/apt/update":
			if (freeEnabled && enterpriseEnabled) || r.FormValue("quiet") != "1" {
				t.Error("rafraîchissement APT avant la bascule des dépôts")
			}
			sequence = append(sequence, "refresh")
			_, _ = fmt.Fprintf(w, `{"data":%q}`, upid)
		case "GET /api2/json/nodes/pve/tasks/" + upid + "/status":
			sequence = append(sequence, "poll")
			_, _ = fmt.Fprint(w, `{"data":{"status":"stopped","exitstatus":"OK"}}`)
		case "GET /api2/json/nodes/pve/apt/versions":
			_, _ = fmt.Fprint(w, `{"data":[]}`)
		case "GET /api2/json/nodes/pve/apt/update":
			sequence = append(sequence, "read")
			_, _ = fmt.Fprint(w, `{"data":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	point(t, srv.URL)

	if _, _, err := run(t, "node", "setup", "pve", "--yes"); err != nil {
		t.Fatal(err)
	}
	// Another repository appears at index zero just after the public repo was
	// added. The stale plan must stop before disabling anything or refreshing.
	if _, _, err := run(t, "node", "setup", "pve", "--no-subscription", "--yes"); err == nil ||
		!strings.Contains(err.Error(), "des changements peuvent déjà être appliqués") ||
		!strings.Contains(err.Error(), "a changé pendant la bascule") {
		t.Fatalf("une cible modifiée doit interrompre la bascule : %v", err)
	}
	for i := range 2 {
		out, _, err := run(t, "node", "setup", "pve", "--no-subscription", "--yes", "-o", "json")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, `"complete": true`) ||
			(i == 0 && (!strings.Contains(out, `"applied": true`) || !strings.Contains(out, `"updates":`))) {
			t.Fatalf("résultat APT absent : %s", out)
		}
	}
	mu.Lock()
	enterpriseEnabled = true
	mu.Unlock()
	if out, _, err := run(t, "node", "setup", "pve", "--no-subscription", "--yes", "-o", "json"); err != nil ||
		!strings.Contains(out, `"applied": true`) {
		t.Fatalf("les dépôts ont changé et doivent être relus puis réparés : %v, %s", err, out)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"refresh", "poll", "read",
		"add",
		"disable", "refresh", "poll", "read",
		"disable", "refresh", "poll", "read",
	}
	if !slices.Equal(sequence, want) {
		t.Errorf("séquence = %v, attendu %v", sequence, want)
	}
}
