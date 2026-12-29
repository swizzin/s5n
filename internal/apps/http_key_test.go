package apps

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testSecret = "0123456789abcdef"

func secretCalls(ctx context.Context, address string) map[string]error {
	_, sabErr := NewSabnzbd(address, "/sabnzbd", testSecret).Servers(ctx)
	_, naviErr := (&Navidrome{client: NewClient(address, nil), Login: "alice"}).passwordWorks(ctx, testSecret)
	return map[string]error{
		"mode=get_config": sabErr,
		"cmd=status":      NewTautulli(address, testSecret).Ping(ctx),
		"/rest/ping":      naviErr,
	}
}

func checkNoSecret(t *testing.T, errs map[string]error) {
	t.Helper()
	for call, err := range errs {
		if err == nil {
			t.Fatalf("%s: no error", call)
		}
		if strings.Contains(err.Error(), testSecret) {
			t.Errorf("%s: the error has the secret: %v", call, err)
		}
		if !strings.Contains(err.Error(), call) {
			t.Errorf("the error does not name the call %q: %v", call, err)
		}
	}
}

func TestErrorsLeaveOutSecretsInTheAddress(t *testing.T) {
	answers := map[string]http.HandlerFunc{
		"error status": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"error repeats the address": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "failed: "+r.URL.String(), http.StatusInternalServerError)
		},
		"not json": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) },
		"cut short": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("{"))
		},
		"no response": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
		"redirect to nowhere": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://127.0.0.1:1/?"+r.URL.RawQuery, http.StatusFound)
		},
		"redirect that doesn't parse": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "/%zz?"+r.URL.RawQuery)
			w.WriteHeader(http.StatusFound)
		},
	}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(answer)
			defer srv.Close()
			checkNoSecret(t, secretCalls(context.Background(), srv.URL))
		})
	}
	t.Run("address that doesn't parse", func(t *testing.T) {
		checkNoSecret(t, secretCalls(context.Background(), "http://127.0.0.1:bad"))
	})
}

func TestATimedOutRequestIsStillATimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	c := NewClient(srv.URL, &http.Client{Timeout: 50 * time.Millisecond})
	err := c.Get(context.Background(), "/api?apikey="+testSecret, nil)
	if !IsTimeout(err) {
		t.Fatalf("IsTimeout(%v) = false", err)
	}
	if strings.Contains(err.Error(), testSecret) {
		t.Fatalf("the error has the secret: %v", err)
	}
}
