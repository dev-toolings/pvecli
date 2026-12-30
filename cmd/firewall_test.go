package cmd

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func fwGuest(t *testing.T, tags string) *[]string {
	t.Helper()
	var writes []string
	options, config := `{}`, `{"tags":"`+tags+`","net0":"virtio=AA,bridge=vmbr0","net1":"virtio=BB,bridge=vmbr1"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		body := `null`
		switch {
		case r.Method != http.MethodGet:
			writes = append(writes, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/api2/json/nodes/pve")+" "+r.Form.Encode())
			if strings.HasSuffix(r.URL.Path, "/firewall/options") {
				options = `{"enable":1,"policy_in":"DROP"}`
			} else {
				config = `{"net0":"virtio=AA,bridge=vmbr0,firewall=1","net1":"virtio=BB,bridge=vmbr1,firewall=1"}`
			}
		case strings.HasSuffix(r.URL.Path, "/firewall/options"):
			body = options
		case strings.HasSuffix(r.URL.Path, "/config"):
			body = config
		}
		_, _ = fmt.Fprintf(w, `{"data":%s}`, body)
	}))
	t.Cleanup(srv.Close)
	point(t, srv.URL)
	return &writes
}

func TestVMFirewallEnable(t *testing.T) {
	writes := fwGuest(t, "")
	args := []string{"vm", "firewall", "enable", "100", "--node", "pve"}

	_, stderr, err := run(t, append(args, "--dry-run")...)
	if err != nil || len(*writes) != 0 || !strings.Contains(stderr, "firewall=1 sur net0, net1") {
		t.Fatalf("--dry-run : %v %v\n%s", err, *writes, stderr)
	}
	// Hors terminal, une VM ne se ferme pas sans --yes.
	if _, _, err := run(t, args...); err == nil || len(*writes) != 0 {
		t.Fatalf("sans --yes : %v %v", err, *writes)
	}
	if _, _, err := run(t, append(args, "--yes")...); err != nil {
		t.Fatal(err)
	}
	if len(*writes) != 2 || !strings.Contains((*writes)[0], "/qemu/100/firewall/options dhcp=1&enable=1&policy_in=DROP") || !strings.Contains((*writes)[1], "net1=") {
		t.Fatalf("écritures = %v", *writes)
	}
}

// Des scripts appellent « lxc firewall » sans --yes : cela doit continuer.
func TestLXCFirewallStillRunsWithoutConfirmation(t *testing.T) {
	writes := fwGuest(t, "")
	_, stderr, err := run(t, "lxc", "firewall", "enable", "221", "--node", "pve")
	if err != nil {
		t.Fatal(err)
	}
	if len(*writes) != 2 || strings.Contains((*writes)[0], "dhcp") || strings.Contains((*writes)[1], "net1") || strings.Contains(stderr, "requête") {
		t.Fatalf("écritures = %v, stderr = %s", *writes, stderr)
	}
}

// Terraform remettrait firewall=0 au prochain apply : la VM se croirait filtrée.
func TestVMFirewallEnableRefusesAGuestOwnedByTerraform(t *testing.T) {
	writes := fwGuest(t, "managed")
	_, _, err := run(t, "vm", "firewall", "enable", "100", "--node", "pve", "--yes")
	if err == nil || !strings.Contains(err.Error(), "firewall = true") || len(*writes) != 0 {
		t.Fatalf("%v %v", err, *writes)
	}
}
