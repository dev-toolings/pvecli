package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/dev-toolings/pvecli/internal/pve"
)

// fwNode imite le firewall d'un hôte tel qu'observé sur PVE 9.3 : une nouvelle
// règle passe en tête, et une suppression dont l'empreinte est périmée est
// refusée.
type fwNode struct {
	rules      []pve.FwRule
	version    int
	writes     []string
	datacenter string
	// onRead simule quelqu'un d'autre, juste après une lecture.
	onRead func(*fwNode)
}

func newFwNode(t *testing.T, rules ...pve.FwRule) *fwNode {
	t.Helper()
	n := &fwNode{rules: rules, datacenter: `{"data":{"enable":1}}`}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		const path = "/api2/json/nodes/pve/firewall/rules"
		switch {
		case r.URL.Path == "/api2/json/cluster/firewall/options":
			if n.datacenter == "" {
				w.WriteHeader(http.StatusForbidden)
			}
			_, _ = fmt.Fprint(w, n.datacenter)
			return
		case r.Method == http.MethodGet && r.URL.Path == path:
			for i := range n.rules {
				n.rules[i].Pos, n.rules[i].Digest = i, strconv.Itoa(n.version)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": n.rules})
			if f := n.onRead; f != nil {
				n.onRead = nil
				f(n)
			}
			return
		case r.Method == http.MethodPost && r.URL.Path == path:
			enable, _ := strconv.Atoi(r.Form.Get("enable"))
			n.insert(pve.FwRule{Type: r.Form.Get("type"), Action: r.Form.Get("action"), Enable: enable, Proto: r.Form.Get("proto"),
				Dport: r.Form.Get("dport"), Source: r.Form.Get("source"), Comment: r.Form.Get("comment")})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, path+"/"):
			if d := r.Form.Get("digest"); d != strconv.Itoa(n.version) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = fmt.Fprint(w, `{"data":null,"message":"detected modified configuration"}`)
				return
			}
			pos, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, path+"/"))
			n.rules = slices.Delete(n.rules, pos, pos+1)
			n.version++
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		n.writes = append(n.writes, r.Method)
		_, _ = fmt.Fprint(w, `{"data":null}`)
	}))
	t.Cleanup(srv.Close)
	point(t, srv.URL)
	return n
}

func (n *fwNode) insert(r pve.FwRule) {
	n.rules = slices.Insert(n.rules, 0, r)
	n.version++
}

func (n *fwNode) comments() string {
	var out []string
	for _, r := range n.rules {
		out = append(out, r.Comment)
	}
	return strings.Join(out, ",")
}

func fwRules() []pve.FwRule {
	return []pve.FwRule{
		{Type: "in", Action: "ACCEPT", Enable: 1, Macro: "SSH", Source: "10.0.0.5", Comment: "ssh"},
		{Type: "in", Action: "ACCEPT", Enable: 1, Proto: "tcp", Dport: "8006", Source: "192.0.2.30", Comment: "supervision"},
		{Type: "in", Action: "DROP", Proto: "tcp", Dport: "25", Iface: "vmbr0", Dest: "192.0.2.1", Sport: "1000", Comment: "coupée"},
	}
}

// Des scripts lisent ces colonnes par position, hors terminal : les huit
// premières sont un contrat. Les critères sans colonne s'affichent à la fin, et
// jamais ne se taisent : « SSH depuis X » n'est pas « tout depuis X ».
func TestNodeFirewallListIsStableAndComplete(t *testing.T) {
	newFwNode(t, fwRules()...)
	stdout, _, err := run(t, "node", "firewall", "ls", "--node", "pve")
	if err != nil {
		t.Fatal(err)
	}
	want := "POS\tSENS\tACTION\tACTIVE\tPROTO\tPORT\tSOURCE\tCOMMENTAIRE\tAUTRES CRITÈRES\n" +
		"0\tin\tACCEPT\toui\t—\t—\t10.0.0.5\tssh\tmacro=SSH\n" +
		"1\tin\tACCEPT\toui\ttcp\t8006\t192.0.2.30\tsupervision\t—\n" +
		"2\tin\tDROP\t—\ttcp\t25\t—\tcoupée\tdest=192.0.2.1 sport=1000 iface=vmbr0\n"
	if stdout != want {
		t.Errorf("obtenu\n%s\nattendu\n%s", stdout, want)
	}

	stdout, _, err = run(t, "node", "firewall", "ls", "--node", "pve", "-o", "json")
	var rules []pve.FwRule
	if err != nil || json.Unmarshal([]byte(stdout), &rules) != nil || len(rules) != 3 || rules[0].Macro != "SSH" {
		t.Errorf("%v %s", err, stdout)
	}

	newFwNode(t)
	if stdout, _, err := run(t, "node", "firewall", "ls", "--node", "pve", "-o", "json"); err != nil || strings.TrimSpace(stdout) == "" || strings.Contains(stdout, "aucune") {
		t.Errorf("sans règle, le JSON reste du JSON : %v %q", err, stdout)
	}
}

func TestNodeFirewallAllow(t *testing.T) {
	n := newFwNode(t, fwRules()...)
	args := []string{"node", "firewall", "allow", "--node", "pve", "--dport", "8006", "--source", "192.0.2.40", "--comment", "poste"}

	stdout, stderr, err := run(t, append(args, "--dry-run")...)
	if err != nil || stdout != "" || len(n.writes) != 0 || !strings.Contains(stderr, "192.0.2.40") {
		t.Errorf("simulation : %v %q %v\n%s", err, stdout, n.writes, stderr)
	}
	// Sans terminal ni --yes : c'est ainsi que des scripts l'appellent.
	stdout, stderr, err = run(t, args...)
	if err != nil || n.comments() != "poste,ssh,supervision,coupée" || n.rules[0].Enable != 1 || !strings.Contains(stdout, "règle ajoutée") {
		t.Errorf("%v %q %s", err, stdout, n.comments())
	}
	if strings.Contains(stderr, "DATACENTER") {
		t.Errorf("le firewall est actif, rien à signaler : %s", stderr)
	}

	n.datacenter = `{"data":{}}`
	if _, stderr, err := run(t, args...); err != nil || !strings.Contains(stderr, "DATACENTER est inactif") {
		t.Errorf("une règle inerte doit être signalée : %v %s", err, stderr)
	}
	n.datacenter = ""
	if _, stderr, err := run(t, args...); err != nil || strings.Contains(stderr, "DATACENTER") {
		t.Errorf("sans droit de lecture, ne rien affirmer : %v %s", err, stderr)
	}

	n.writes = nil
	for _, bad := range [][]string{{"--dport", "22"}, {"--source", "192.0.2.1"}, {"--dport", "80", "--source", "192.0.2.1", "--proto", "icmp"}} {
		if _, _, err := run(t, append([]string{"node", "firewall", "allow", "--node", "pve"}, bad...)...); err == nil || len(n.writes) != 0 {
			t.Errorf("%v : %v %v", bad, err, n.writes)
		}
	}
}

func TestNodeFirewallRemove(t *testing.T) {
	n := newFwNode(t, fwRules()...)
	stdout, stderr, err := run(t, "node", "firewall", "rm", "1", "--node", "pve", "--dry-run")
	if err != nil || stdout != "" || len(n.writes) != 0 || !strings.Contains(stderr, "tcp/8006 depuis 192.0.2.30 (supervision)") {
		t.Errorf("la simulation doit montrer la règle visée : %v %q\n%s", err, stdout, stderr)
	}
	stdout, _, err = run(t, "node", "firewall", "rm", "1", "--node", "pve")
	if err != nil || n.comments() != "ssh,coupée" || !strings.Contains(stdout, "supervision") {
		t.Errorf("%v %q %s", err, stdout, n.comments())
	}
	for _, pos := range []string{"9", "abc"} {
		if _, _, err := run(t, "node", "firewall", "rm", pos, "--node", "pve"); err == nil || n.comments() != "ssh,coupée" {
			t.Errorf("rm %s : %v %s", pos, err, n.comments())
		}
	}

	// Une règle ajoutée entre la lecture et la suppression décale tout : sans
	// l'empreinte, c'est une autre règle qui partirait.
	n.onRead = func(n *fwNode) { n.insert(pve.FwRule{Type: "in", Action: "ACCEPT", Comment: "concurrente"}) }
	if _, _, err := run(t, "node", "firewall", "rm", "1", "--node", "pve"); err == nil || n.comments() != "concurrente,ssh,coupée" {
		t.Errorf("rien ne devait être supprimé : %v %s", err, n.comments())
	}
}
