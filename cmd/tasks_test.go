package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dev-toolings/pvecli/internal/pve"
	"github.com/dev-toolings/pvecli/internal/service"
)

const remoteTaskUPID = "UPID:pve2:000006FD:000043CD:6A6CAD90:vzdump:211:root@pam:"

func TestTaskListAcrossNodesWithFilters(t *testing.T) {
	localUPID := strings.Replace(remoteTaskUPID, ":pve2:", ":pve:", 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/nodes":
			_, _ = fmt.Fprint(w, `{"data":[{"node":"pve","status":"online"},{"node":"pve2","status":"online"}]}`)
		case "/api2/json/nodes/pve/tasks", "/api2/json/nodes/pve2/tasks":
			q := r.URL.Query()
			since, err := strconv.ParseInt(q.Get("since"), 10, 64)
			cutoff := time.Now().Add(-time.Hour).Unix()
			if err != nil || since < cutoff-5 || since > cutoff+5 ||
				q.Get("vmid") != "211" || q.Get("statusfilter") != "error" || q.Get("limit") != "1" {
				t.Errorf("filtres transmis : %s", r.URL.RawQuery)
			}
			upid, start := localUPID, 100
			if strings.Contains(r.URL.Path, "/pve2/") {
				upid, start = remoteTaskUPID, 200
			}
			_, _ = fmt.Fprintf(w, `{"data":[{"upid":%q,"starttime":%d,"status":"backup failed"}]}`, upid, start)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	point(t, srv.URL)

	out, _, err := run(t, "task", "ls", "--all", "--since", "1h", "--vmid", "211", "--errors", "--limit", "1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, remoteTaskUPID) || strings.Contains(out, localUPID) {
		t.Fatalf("la liste doit contenir l'UPID complet de la tâche la plus récente : %s", out)
	}
}

func TestTaskLogFollowsRemoteTaskThroughFinalPage(t *testing.T) {
	const finalLines = 425
	var statusReads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/nodes/pve2/tasks/" + remoteTaskUPID + "/status":
			if statusReads.Add(1) == 1 {
				_, _ = fmt.Fprint(w, `{"data":{"status":"running"}}`)
			} else {
				_, _ = fmt.Fprint(w, `{"data":{"status":"stopped","exitstatus":"backup failed"}}`)
			}
		case "/api2/json/nodes/pve2/tasks/" + remoteTaskUPID + "/log":
			start, _ := strconv.Atoi(r.URL.Query().Get("start"))
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			if limit <= 0 {
				t.Errorf("limite de page absente : %s", r.URL.RawQuery)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			total := 1
			if statusReads.Load() >= 2 {
				total = finalLines
			}
			lines := []pve.LogLine{}
			for i := start + 1; i <= min(start+limit, total); i++ {
				lines = append(lines, pve.LogLine{N: i, Text: fmt.Sprintf("ligne %d", i)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": lines, "total": total})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	point(t, srv.URL)

	out, _, err := run(t, "task", "log", remoteTaskUPID, "--follow")
	var taskErr *service.TaskError
	if !errors.As(err, &taskErr) || !strings.Contains(err.Error(), "backup failed") {
		t.Fatalf("échec final attendu, reçu : %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != finalLines {
		t.Fatalf("journal incomplet : %d lignes sur %d", len(lines), finalLines)
	}
	for i, line := range lines {
		if want := fmt.Sprintf("ligne %d", i+1); line != want {
			t.Fatalf("ligne %d : %q, attendu %q", i+1, line, want)
		}
	}
}

func TestTaskLogTailUsesEndOfRemoteLog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api2/json/nodes/pve2/tasks/"+remoteTaskUPID+"/log" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.RawQuery {
		case "limit=1&start=0":
			_, _ = fmt.Fprint(w, `{"data":[{"n":1,"t":"début"}],"total":"100"}`)
		case "limit=2&start=98":
			_, _ = fmt.Fprint(w, `{"data":[{"n":99,"t":"avant-dernière"},{"n":100,"t":"dernière"}],"total":"100"}`)
		default:
			t.Errorf("page inattendue : %s", r.URL.RawQuery)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	point(t, srv.URL)

	out, _, err := run(t, "task", "log", remoteTaskUPID, "--tail", "2")
	if err != nil {
		t.Fatal(err)
	}
	if out != "avant-dernière\ndernière\n" {
		t.Fatalf("fin du journal inattendue : %q", out)
	}
}
