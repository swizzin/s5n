package wiring

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// navStep is the receipt row for the account's Subsonic password.
const navStep = "navidrome/account"

// navServer answers the three routes the Job uses: the first-run route, the Subsonic
// ping and the header-authenticated account API.
type navServer struct {
	users   bool
	setup   bool
	pingOK  bool
	own     bool
	regular bool
}

func (n *navServer) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/createAdmin":
			if n.setup {
				http.Error(w, "setup complete", http.StatusForbidden)
				return
			}
			n.setup, n.pingOK = true, true
			_, _ = w.Write([]byte(`{}`))
		case "/rest/ping":
			status := "failed"
			if n.pingOK {
				status = "ok"
			}
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"` + status + `"}}`))
		case "/api/user":
			if n.regular {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte(`[{"id":"u1","userName":"alice","name":"alice","isAdmin":true}]`))
		case "/api/user/u1":
			if n.own {
				http.Error(w, "current password required", http.StatusUnprocessableEntity)
				return
			}
			n.pingOK = true
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}
}

func navRunner(t *testing.T, n *navServer) *Runner {
	t.Helper()
	srv := httptest.NewServer(n.handler())
	t.Cleanup(srv.Close)
	password := filepath.Join(t.TempDir(), "navidrome-user-password")
	if err := os.WriteFile(password, []byte("printed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &Runner{
		Config: Config{TimeoutSeconds: 5, Navidrome: &NavidromeConfig{
			URL: srv.URL, Username: "alice", PasswordFile: password,
		}},
		Now: func() time.Time { return time.Unix(0, 0).UTC() },
	}
}

func TestWiringMakesNavidromeTheFirstAccount(t *testing.T) {
	res, err := navRunner(t, &navServer{}).Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	var found bool
	for _, step := range res.Steps {
		if step.Name == navStep {
			found = true
			if step.Result != "ok" || step.Detail != "created" {
				t.Fatalf("%s = %+v, want ok/created", navStep, step)
			}
		}
	}
	if !found {
		t.Fatalf("the receipt has no %s row: %+v", navStep, res.Steps)
	}
}

// A later run reads the password back through the Subsonic API: unchanged, and no
// write.
func TestWiringLeavesNavidromesWorkingPassword(t *testing.T) {
	n := &navServer{setup: true, users: true, pingOK: true}
	res, err := navRunner(t, n).Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, step := range res.Steps {
		if step.Name == navStep && step.Detail != "unchanged" {
			t.Fatalf("%s = %+v, want unchanged", navStep, step)
		}
	}
	if res.Writes.Updated != 0 {
		t.Fatalf("the run changed %d objects", res.Writes.Updated)
	}
}

// A migrated server keeps its own administrator: box's login is a regular user there,
// so the run says so instead of failing the release.
func TestWiringReportsNavidromesOwnAdministrator(t *testing.T) {
	n := &navServer{setup: true, users: true, regular: true}
	res, err := navRunner(t, n).Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, step := range res.Steps {
		if step.Name == navStep {
			if step.Result != "pending" || step.Detail == "" {
				t.Fatalf("%s = %+v, want pending with a reason", navStep, step)
			}
		}
	}
}

// A password a person set is theirs: the run says so instead of failing the release.
func TestWiringReportsNavidromesOwnPassword(t *testing.T) {
	n := &navServer{setup: true, users: true, own: true}
	res, err := navRunner(t, n).Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, step := range res.Steps {
		if step.Name == navStep {
			if step.Result != "pending" {
				t.Fatalf("%s = %+v, want pending", navStep, step)
			}
			if step.Detail == "" {
				t.Fatalf("%s gives no reason", navStep)
			}
		}
	}
}
