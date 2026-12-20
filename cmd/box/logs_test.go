package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/update"
)

// logsFlagsFor parses args the way runLogs does, and hands back the app.
func logsFlagsFor(t *testing.T, args ...string) (string, *logsFlags, error) {
	t.Helper()
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o := addLogsFlags(fs)
	app, err := logsArgs(fs, o, args)
	return app, o, err
}

// TestLogsArgs: the app with flags on either side of it, the default line count, and
// every bad usage box refuses.
func TestLogsArgs(t *testing.T) {
	for _, c := range []struct {
		name       string
		args       []string
		wantApp    string
		wantLines  int64
		wantFollow bool
		wantErr    string
	}{
		{name: "the app alone", args: []string{"sonarr"}, wantApp: "sonarr", wantLines: logsLines},
		{name: "flags before the app", args: []string{"--lines", "5", "--follow", "sonarr"}, wantApp: "sonarr", wantLines: 5, wantFollow: true},
		{name: "flags after the app", args: []string{"sonarr", "--lines", "5", "-f"}, wantApp: "sonarr", wantLines: 5, wantFollow: true},
		{name: "the short follow after the app", args: []string{"sonarr", "-f"}, wantApp: "sonarr", wantLines: logsLines, wantFollow: true},
		{name: "no app", args: nil, wantErr: "logs takes the app"},
		{name: "two apps", args: []string{"sonarr", "radarr"}, wantErr: `"radarr" is not a flag`},
		{name: "negative lines", args: []string{"sonarr", "--lines", "-1"}, wantErr: "--lines takes 0 or more"},
		{name: "follow and previous", args: []string{"sonarr", "--follow", "--previous"}, wantErr: "--previous is a run that has ended"},
		{name: "a flag with no value", args: []string{"sonarr", "--lines"}, wantErr: "flag needs an argument"},
		{name: "an unknown flag", args: []string{"--nope", "sonarr"}, wantErr: "flag provided but not defined"},
	} {
		t.Run(c.name, func(t *testing.T) {
			app, o, err := logsFlagsFor(t, c.args...)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("logsArgs(%v) = %v, want %q", c.args, err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("logsArgs(%v): %v", c.args, err)
			}
			if app != c.wantApp || *o.lines != c.wantLines || *o.follow != c.wantFollow {
				t.Fatalf("logsArgs(%v) = app %q lines %d follow %v, want %q %d %v",
					c.args, app, *o.lines, *o.follow, c.wantApp, c.wantLines, c.wantFollow)
			}
			if *o.previous {
				t.Fatalf("logsArgs(%v) set --previous", c.args)
			}
		})
	}
}

// TestLogsHelpShowsTheShortFollow: the page names -f where a person looks for it.
func TestLogsHelpShowsTheShortFollow(t *testing.T) {
	out, errOut, code := runHelp(t, "logs -h")
	if code != 0 || errOut != "" {
		t.Fatalf("box logs -h exited %d; stderr:\n%s", code, errOut)
	}
	if !strings.Contains(out, "-f for short") {
		t.Fatalf("box logs -h does not show -f:\n%s", out)
	}
}

// TestLogsBadUsageExitsTwo: a refused argument is the command's usage answer.
func TestLogsBadUsageExitsTwo(t *testing.T) {
	for _, args := range []string{"logs", "logs sonarr radarr", "logs sonarr --lines -1", "logs sonarr --follow --previous"} {
		t.Run(args, func(t *testing.T) {
			_, errOut, code := runHelp(t, args)
			if code != 2 {
				t.Fatalf("box %s exited %d, want 2\nstderr:\n%s", args, code, errOut)
			}
			if !strings.Contains(errOut, "✗ ") {
				t.Fatalf("box %s does not say what was wrong in the run's own gutter:\n%s", args, errOut)
			}
		})
	}
}

// TestLogsAFailedReadExitsOne: a read box cannot make is exit 1, not a usage error.
func TestLogsAFailedReadExitsOne(t *testing.T) {
	dir := t.TempDir()
	grant := filepath.Join(dir, "grant.yaml")
	if err := os.WriteFile(grant, []byte("namespace: testbox\ngateway:\n  host: box.example.com\nallow: [all]\nstorage:\n  data:\n    path: /data\n  config:\n    path: /config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	values := filepath.Join(dir, "values.yaml")
	if err := os.WriteFile(values, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := runHelp(t, "logs sonarr --grant "+grant+" --values "+values+" --kubeconfig "+filepath.Join(dir, "absent"))
	if code != 1 {
		t.Fatalf("box logs with no kubeconfig exited %d, want 1\nstderr:\n%s", code, errOut)
	}
	if !strings.Contains(errOut, "explicit kubeconfig") {
		t.Fatalf("box logs does not name the kubeconfig it could not read:\n%s", errOut)
	}
}

// logsCopy is the one cluster read printLogs makes: what it was asked, and what it
// answers.
type logsCopy struct {
	app  string
	opts update.LogOptions
	text string
	err  error
}

func (c *logsCopy) Logs(_ context.Context, app string, o update.LogOptions) (io.ReadCloser, error) {
	c.app, c.opts = app, o
	if c.err != nil {
		return nil, c.err
	}
	return io.NopCloser(strings.NewReader(c.text)), nil
}

// logsFiles writes the two files printLogs reads before any cluster exists.
func logsFiles(t *testing.T) (grant, values, kubeconfig string) {
	t.Helper()
	dir := t.TempDir()
	grant = filepath.Join(dir, "grant.yaml")
	if err := os.WriteFile(grant, []byte("namespace: testbox\ngateway:\n  host: box.example.com\nallow: [all]\nstorage:\n  data:\n    path: /data\n  config:\n    path: /config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	values = filepath.Join(dir, "values.yaml")
	if err := os.WriteFile(values, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	kubeconfig = filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(kubeconfig, []byte("apiVersion: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return grant, values, kubeconfig
}

// TestPrintLogsCopiesTheStream: the app and the flags reach the read, and its bytes
// reach stdout unchanged.
func TestPrintLogsCopiesTheStream(t *testing.T) {
	grant, values, kubeconfig := logsFiles(t)
	fake := &logsCopy{text: "line one\nline two\n"}
	previous := logsWorkloads
	logsWorkloads = func(string, string) (logsReader, error) { return fake, nil }
	t.Cleanup(func() { logsWorkloads = previous })

	var out bytes.Buffer
	o := &logsFlags{
		follow:     boolPtr(true),
		previous:   boolPtr(false),
		lines:      int64Ptr(12),
		record:     strPtr(""),
		grantPath:  strPtr(grant),
		valuesPath: strPtr(values),
		kubeconfig: strPtr(kubeconfig),
	}
	if err := printLogs(context.Background(), o, "sonarr", &out); err != nil {
		t.Fatalf("printLogs: %v", err)
	}
	if out.String() != fake.text {
		t.Fatalf("printLogs wrote %q, want %q", out.String(), fake.text)
	}
	if fake.app != "sonarr" || fake.opts != (update.LogOptions{Lines: 12, Follow: true}) {
		t.Fatalf("printLogs asked for %q %+v", fake.app, fake.opts)
	}
}

// TestPrintLogsReportsAReadFailure: a stream that cannot be read is the command's
// error, not a partial success.
func TestPrintLogsReportsAReadFailure(t *testing.T) {
	grant, values, kubeconfig := logsFiles(t)
	fake := &logsCopy{err: errors.New("no such pod")}
	previous := logsWorkloads
	logsWorkloads = func(string, string) (logsReader, error) { return fake, nil }
	t.Cleanup(func() { logsWorkloads = previous })

	o := &logsFlags{
		follow:     boolPtr(false),
		previous:   boolPtr(false),
		lines:      int64Ptr(logsLines),
		record:     strPtr(""),
		grantPath:  strPtr(grant),
		valuesPath: strPtr(values),
		kubeconfig: strPtr(kubeconfig),
	}
	err := printLogs(context.Background(), o, "sonarr", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "no such pod") {
		t.Fatalf("printLogs = %v, want the read's error", err)
	}
}

func boolPtr(v bool) *bool    { return &v }
func int64Ptr(v int64) *int64 { return &v }
func strPtr(v string) *string { return &v }

// logs refuses an old or no-allow grant before it opens a log stream and names the
// old key or missing allow.
func TestPrintLogsRefusesOldAndNoAllowGrants(t *testing.T) {
	oldGrant := "namespace: testbox\ngateway:\n  host: box.example.com\nstorage:\n  data:\n    path: /data\n  config:\n    path: /config\napps:\n  sonarr:\n    enabled: true\n"
	noAllow := "namespace: testbox\ngateway:\n  host: box.example.com\nstorage:\n  data:\n    path: /data\n  config:\n    path: /config\n"
	for _, tc := range []struct {
		name  string
		grant string
		want  string
	}{
		{"an old grant", oldGrant, "apps.sonarr.enabled"},
		{"no allow list", noAllow, "allow is missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			grant := filepath.Join(dir, "grant.yaml")
			values := filepath.Join(dir, "values.yaml")
			kubeconfig := filepath.Join(dir, "kubeconfig")
			for path, body := range map[string]string{grant: tc.grant, values: "{}\n", kubeconfig: "apiVersion: v1\n"} {
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			called := false
			previous := logsWorkloads
			logsWorkloads = func(string, string) (logsReader, error) {
				called = true
				return &logsCopy{text: "should not stream\n"}, nil
			}
			t.Cleanup(func() { logsWorkloads = previous })
			o := &logsFlags{
				follow:     boolPtr(false),
				previous:   boolPtr(false),
				lines:      int64Ptr(logsLines),
				record:     strPtr(""),
				grantPath:  strPtr(grant),
				valuesPath: strPtr(values),
				kubeconfig: strPtr(kubeconfig),
			}
			var out bytes.Buffer
			err := printLogs(context.Background(), o, "sonarr", &out)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("printLogs = %v, want a refusal naming %q", err, tc.want)
			}
			if called {
				t.Fatal("a refused logs read opened the cluster")
			}
			if out.Len() != 0 {
				t.Fatalf("a refused logs read streamed:\n%s", out.String())
			}
		})
	}
}
