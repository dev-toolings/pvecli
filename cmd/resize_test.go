package cmd

import (
	"strings"
	"testing"

	"github.com/dev-toolings/pvecli/internal/pve"
	"github.com/dev-toolings/pvecli/internal/testutil"
)

func TestBootDiskIgnoresCDROMsAndNeverGuesses(t *testing.T) {
	cases := map[string]struct {
		cfg  pve.GuestConfig
		want string
	}{
		"boot order": {pve.GuestConfig{"boot": "order=ide2;scsi1;scsi0", "ide2": "local-lvm:vm-1-cloudinit,media=cdrom,size=4M",
			"scsi0": "local-lvm:vm-1-disk-0,size=3G", "scsi1": "local-lvm:vm-1-disk-1,size=32G"}, "scsi1"},
		"only disk": {pve.GuestConfig{"virtio0": "local-lvm:vm-1-disk-0,size=3G", "scsihw": "virtio-scsi-single"}, "virtio0"},
		"ambiguous": {pve.GuestConfig{"scsi0": "local-lvm:vm-1-disk-0,size=3G", "scsi1": "local-lvm:vm-1-disk-1,size=3G"}, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := bootDisk(tc.cfg); got != tc.want {
				t.Errorf("bootDisk = %q, want %q", got, tc.want)
			}
		})
	}
}

func resizeRoutes() map[string]string {
	return map[string]string{
		"GET /api2/json/nodes/pve/qemu/210/status/current": "qemu-status.json",
		"GET /api2/json/nodes/pve/qemu/210/config":         "qemu-config-managed.json",
		"PUT /api2/json/nodes/pve/qemu/210/resize":         "upid.json",
		"GET /api2/json/nodes/pve/tasks":                   "tasks.json",
	}
}

func TestResizeDryRunShowsTheDiskAndWritesNothing(t *testing.T) {
	srv := testutil.New(t, "../testdata", resizeRoutes())
	point(t, srv.URL)

	stdout, stderr, err := run(t, "vm", "resize", "210", "40g", "--node", "pve", "--dry-run")
	if err != nil {
		t.Fatalf("resize --dry-run : %v", err)
	}
	for _, want := range []string{"/nodes/pve/qemu/210/resize", "scsi0", "20G → 40G"} {
		if !strings.Contains(stdout+stderr, want) {
			t.Errorf("le plan doit montrer %q :\n%s%s", want, stdout, stderr)
		}
	}
	for _, req := range srv.Requests {
		if !strings.HasPrefix(req, "GET ") {
			t.Errorf("--dry-run a écrit : %s", req)
		}
	}
}

func TestResizeRefusesABadSizeOrDisk(t *testing.T) {
	for name, args := range map[string][]string{
		"without unit": {"40"},
		"shrink sign":  {"-10G"},
		"unknown disk": {"40G", "--disk", "scsi7"},
		"cloud-init":   {"40G", "--disk", "ide2"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := testutil.New(t, "../testdata", resizeRoutes())
			point(t, srv.URL)
			if _, _, err := run(t, append([]string{"vm", "resize", "210", "--node", "pve", "--yes"}, args...)...); err == nil {
				t.Fatal("la demande doit être refusée")
			}
			for _, req := range srv.Requests {
				if strings.HasPrefix(req, "PUT ") {
					t.Errorf("une écriture est partie : %s", req)
				}
			}
		})
	}
}
