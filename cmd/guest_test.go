package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dev-toolings/pvecli/internal/testutil"
)

// Le ratio mémoire seul est le chiffre le plus trompeur de la CLI. PVE le
// calcule comme total_mem moins free_mem, relevé sur virtio-balloon : le cache
// de pages de l'invité y compte comme occupé, et une VM Docker en bonne santé
// affiche donc près de 100 %. La ligne doit porter de quoi lever le doute sans
// quitter la commande, sinon l'opérateur part chercher une fuite qui n'existe
// pas. Le premier chiffre vient donc de l'agent invité, et celui de PVE reste
// à côté pour rapprocher la ligne de la console.
func TestLaLigneMemoireDesamorceLeRatioTrompeur(t *testing.T) {
	srv := testutil.New(t, "../testdata", map[string]string{
		"GET /api2/json/nodes/pve/qemu/211/config":          "qemu-config.json",
		"GET /api2/json/nodes/pve/qemu/211/status/current":  "qemu-status.json",
		"GET /api2/json/nodes/pve/qemu/211/agent/file-read": "agent-meminfo.json",
	})
	point(t, srv.URL)

	stdout, _, err := run(t, "vm", "show", "211", "--node", "pve")
	if err != nil {
		t.Fatalf("vm show : %v", err)
	}

	for _, want := range []string{
		"1.6 GiB / 2.0 GiB", // la mémoire réelle, sans le cache
		"Proxmox 390.6 MiB", // le chiffre d'origine, toujours là
		"libre invité 1.5 GiB",
		"hôte 536.3 MiB",
		"pression 0.00 %",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("la ligne mémoire ne contient pas %q :\n%s", want, stdout)
		}
	}

	// `full` à zéro est la lecture normale : la mentionner à chaque fois
	// noierait le seul cas où elle veut dire quelque chose.
	if strings.Contains(stdout, "bloqué") {
		t.Errorf("« bloqué » ne doit apparaître que si full dépasse zéro :\n%s", stdout)
	}

}

// Sans agent, le chiffre de PVE est le seul disponible : il reste affiché,
// mais la ligne doit dire qu'il compte le cache.
func TestSansAgentLaLigneMemoireSignaleLeCache(t *testing.T) {
	srv := testutil.New(t, "../testdata", map[string]string{
		"GET /api2/json/nodes/pve/qemu/211/config":         "qemu-config.json",
		"GET /api2/json/nodes/pve/qemu/211/status/current": "qemu-status.json",
	})
	point(t, srv.URL)

	stdout, _, err := run(t, "vm", "show", "211", "--node", "pve")
	if err != nil {
		t.Fatalf("vm show : %v", err)
	}
	for _, want := range []string{"390.6 MiB / 2.0 GiB", "cache inclus"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("la ligne mémoire ne contient pas %q :\n%s", want, stdout)
		}
	}
}

// La liste doit donner la même lecture que « vm mem » : le cache de pages ne
// compte pas, et une VM sans agent ne fait pas échouer la commande.
func TestLaListeNeCompteQueLaMemoireReelle(t *testing.T) {
	routes := map[string]string{"GET /api2/json/nodes/pve/qemu": "qemu.json"}

	srv := testutil.New(t, "../testdata", routes)
	point(t, srv.URL)
	stdout, _, err := run(t, "vm", "ls", "--node", "pve")
	if err != nil {
		t.Fatalf("vm ls sans agent : %v", err)
	}
	if !strings.Contains(stdout, "cache inclus") {
		t.Errorf("sans agent, la cellule doit signaler le cache :\n%s", stdout)
	}

	routes["GET /api2/json/nodes/pve/qemu/211/agent/file-read"] = "agent-meminfo.json"
	stdout, _, err = run(t, "vm", "ls", "--node", "pve")
	if err != nil {
		t.Fatalf("vm ls avec agent : %v", err)
	}
	if !strings.Contains(stdout, "1.6 GiB / ") || strings.Contains(stdout, "cache inclus") {
		t.Errorf("avec agent, la cellule doit porter la mémoire réelle :\n%s", stdout)
	}
}

// Trois VM : un agent qui répond, un qui ne répond pas, une VM arrêtée. Chacune
// doit garder sa lecture, et seules les VM en marche coûtent un appel à l'agent.
func TestLaListeMelangeAgentsPresentsEtAbsents(t *testing.T) {
	srv := testutil.New(t, "../testdata", map[string]string{
		"GET /api2/json/nodes/pve/qemu":                     "qemu-mixed.json",
		"GET /api2/json/nodes/pve/qemu/211/agent/file-read": "agent-meminfo.json",
	})
	point(t, srv.URL)

	stdout, _, err := run(t, "vm", "ls", "--node", "pve", "-o", "json")
	if err != nil {
		t.Fatalf("vm ls : %v", err)
	}
	var guests []struct {
		VMID    int   `json:"vmid"`
		Mem     int64 `json:"mem"`
		MemReal int64 `json:"memreal"`
	}
	if err := json.Unmarshal([]byte(stdout), &guests); err != nil {
		t.Fatalf("json : %v\n%s", err, stdout)
	}
	if len(guests) != 3 {
		t.Fatalf("guests = %d, want 3", len(guests))
	}
	if g := guests[0]; g.MemReal == 0 || g.Mem != 7000000000 {
		t.Errorf("211 : mem doit rester le chiffre de PVE et memreal être rempli : %+v", g)
	}
	if g := guests[1]; g.MemReal != 0 || g.Mem != 1000000000 {
		t.Errorf("212 sans agent : memreal doit rester absent : %+v", g)
	}

	reads := 0
	for _, r := range srv.Requests {
		if strings.HasSuffix(r, "/agent/file-read") {
			reads++
		}
		if strings.Contains(r, "/qemu/213/") {
			t.Errorf("une VM arrêtée ne doit pas être interrogée : %s", r)
		}
	}
	if reads != 2 {
		t.Errorf("lectures agent = %d, want 2 : %v", reads, srv.Requests)
	}
}

// Une VM écartée par --tag ne doit coûter aucun aller-retour : un agent bloqué
// sur une VM sans rapport ralentirait la commande pour rien.
func TestLeFiltreDeTagPrecedeLesLecturesAgent(t *testing.T) {
	srv := testutil.New(t, "../testdata", map[string]string{
		"GET /api2/json/nodes/pve/qemu":                     "qemu-mixed.json",
		"GET /api2/json/nodes/pve/qemu/211/agent/file-read": "agent-meminfo.json",
	})
	point(t, srv.URL)

	if _, _, err := run(t, "vm", "ls", "--node", "pve", "--tag", "garde"); err != nil {
		t.Fatalf("vm ls --tag : %v", err)
	}
	read211 := false
	for _, r := range srv.Requests {
		if strings.Contains(r, "/qemu/212/") {
			t.Errorf("212 est écartée par --tag et ne doit pas être lue : %s", r)
		}
		read211 = read211 || strings.Contains(r, "/qemu/211/agent/file-read")
	}
	if !read211 {
		t.Errorf("211 porte le tag et doit être lue : %v", srv.Requests)
	}
}

// Un filtre qui ne garde rien doit rester un tableau vide : `jq` s'arrête sur null.
func TestUnTagSansResultatRendUnTableauVide(t *testing.T) {
	srv := testutil.New(t, "../testdata", map[string]string{
		"GET /api2/json/nodes/pve/qemu": "qemu-mixed.json",
	})
	point(t, srv.URL)

	stdout, _, err := run(t, "vm", "ls", "--node", "pve", "--tag", "absent", "-o", "json")
	if err != nil {
		t.Fatalf("vm ls --tag : %v", err)
	}
	if strings.TrimSpace(stdout) != "[]" {
		t.Errorf("sortie = %q, want []", stdout)
	}
}

// --all doit additionner les nœuds : chaque tour de boucle ajoute ses invités.
func TestAllGardeLesInvitesDeChaqueNoeud(t *testing.T) {
	srv := testutil.New(t, "../testdata", map[string]string{
		"GET /api2/json/nodes":           "nodes-two.json",
		"GET /api2/json/nodes/pve/qemu":  "qemu.json",
		"GET /api2/json/nodes/pve2/qemu": "qemu-mixed.json",
	})
	point(t, srv.URL)

	stdout, _, err := run(t, "vm", "ls", "--all", "-o", "json")
	if err != nil {
		t.Fatalf("vm ls --all : %v", err)
	}
	var guests []struct {
		VMID int `json:"vmid"`
	}
	if err := json.Unmarshal([]byte(stdout), &guests); err != nil {
		t.Fatalf("json : %v\n%s", err, stdout)
	}
	if len(guests) != 4 {
		t.Errorf("guests = %d, want 4 (1 + 3) :\n%s", len(guests), stdout)
	}
}

// Un conteneur n'a pas d'agent QEMU, et PVE retire déjà son cache : sa cellule
// reste le chiffre de PVE, sans appel de plus.
func TestUnConteneurEnMarcheNInterrogePasLAgent(t *testing.T) {
	srv := testutil.New(t, "../testdata", map[string]string{
		"GET /api2/json/nodes/pve/qemu": "qemu-empty.json",
		"GET /api2/json/nodes/pve/lxc":  "lxc-running.json",
	})
	point(t, srv.URL)

	stdout, _, err := run(t, "guest", "ls", "--node", "pve")
	if err != nil {
		t.Fatalf("guest ls : %v", err)
	}
	if strings.Contains(stdout, "cache inclus") {
		t.Errorf("un conteneur ne compte pas le cache :\n%s", stdout)
	}
	if len(srv.Requests) != 2 {
		t.Errorf("seuls les deux index doivent être lus, requêtes = %v", srv.Requests)
	}
}

// Les lectures partent en parallèle, mais pas au-delà des workers de pvedaemon.
func TestLesLecturesAgentRestentPlafonnees(t *testing.T) {
	meminfo, err := os.ReadFile("../testdata/agent-meminfo.json")
	if err != nil {
		t.Fatal(err)
	}
	var inFlight, peak atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/agent/file-read") {
			var vms []string
			for id := 1; id <= 3*agentReadSlots; id++ {
				vms = append(vms, fmt.Sprintf(`{"vmid":%d,"status":"running"}`, id))
			}
			_, _ = fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(vms, ","))
			return
		}
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		time.Sleep(20 * time.Millisecond)
		_, _ = w.Write(meminfo)
	}))
	t.Cleanup(srv.Close)
	point(t, srv.URL)

	if _, _, err := run(t, "vm", "ls", "--node", "pve"); err != nil {
		t.Fatalf("vm ls : %v", err)
	}
	if got := peak.Load(); got < 2 || got > agentReadSlots {
		t.Errorf("lectures simultanées = %d, want entre 2 et %d", got, agentReadSlots)
	}
}

// --raw promet la réponse de l'API telle quelle : aucun appel à l'agent.
func TestShowRawNInterrogePasLAgent(t *testing.T) {
	srv := testutil.New(t, "../testdata", map[string]string{
		"GET /api2/json/nodes/pve/qemu/211/config":          "qemu-config.json",
		"GET /api2/json/nodes/pve/qemu/211/status/current":  "qemu-status.json",
		"GET /api2/json/nodes/pve/qemu/211/agent/file-read": "agent-meminfo.json",
	})
	point(t, srv.URL)

	if _, _, err := run(t, "vm", "show", "211", "--node", "pve", "--raw"); err != nil {
		t.Fatalf("vm show --raw : %v", err)
	}
	if len(srv.Requests) != 2 {
		t.Errorf("--raw ne doit lire que config et status, requêtes = %v", srv.Requests)
	}
}

// Un conteneur ne rapporte ni freemem, ni memhost : ces chiffres viennent de
// virtio-balloon et du process QEMU, dont un LXC n'a ni l'un ni l'autre. Zéro
// n'y est pas une mesure mais une absence, et la ligne doit retomber sur le
// ratio nu plutôt que d'annoncer « libre invité 0 B », qui se lirait comme une
// alerte. Le PSI, lui, existe bien côté conteneur et doit rester affiché.
func TestSurUnConteneurLaLigneMemoireNInventePasLesChiffresAbsents(t *testing.T) {
	srv := testutil.New(t, "../testdata", map[string]string{
		"GET /api2/json/nodes/pve/lxc/121/config":         "qemu-config.json",
		"GET /api2/json/nodes/pve/lxc/121/status/current": "lxc-status-running.json",
	})
	point(t, srv.URL)

	stdout, _, err := run(t, "lxc", "show", "121", "--node", "pve")
	if err != nil {
		t.Fatalf("lxc show : %v", err)
	}

	if !strings.Contains(stdout, "275.0 MiB / 4.0 GiB") {
		t.Errorf("le ratio doit rester affiché :\n%s", stdout)
	}
	for _, absent := range []string{"libre invité", "hôte "} {
		if strings.Contains(stdout, absent) {
			t.Errorf("%q n'existe pas sur un LXC et ne doit pas être inventé :\n%s", absent, stdout)
		}
	}
	// Zéro est la lecture normale d'un compteur PSI, et elle est informative :
	// elle dit « aucune pression », ce qui n'est pas « je n'en sais rien ».
	if !strings.Contains(stdout, "pression 0.00 %") {
		t.Errorf("une pression nulle est une mesure, pas une absence :\n%s", stdout)
	}
}
