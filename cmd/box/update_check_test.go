package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/update"
)

// A check below the install floor lists the stone and returns before any strict
// parser or record repair. The old install's values, grant and record must reach
// the stone untouched, and the check must leave no state file behind.
func TestUpdateCheckBelowFloorWritesNothing(t *testing.T) {
	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "kubeconfig")
	record := filepath.Join(dir, "cluster.yaml")
	grant := filepath.Join(dir, "root.yaml")
	values := filepath.Join(dir, "values.yaml")
	files := map[string]string{
		kubeconfig: "apiVersion: v1\nkind: Config\n",
		// The old record shape: bootstrap's completion would add the missing fields.
		record: fmt.Sprintf("kubeconfig: %q\ndistribution: k3s\nnodes: 1\n", kubeconfig),
		// The pre-allowlist grant shape: no strict parse may migrate it.
		grant:  "# root's old grant\nnamespace: seedbox\nlogin: alice\nstorage:\n  data:\n    path: /srv/s5n/data\n  config:\n    path: /srv/s5n/config\napps:\n  qbittorrent:\n    enabled: true\n  sonarr:\n    enabled: true\n",
		values: "# alice's tuning\ntls:\n  issuer: selfsigned\nwiring:\n  image:\n    tag: 0.9.0\n",
	}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("BOX_LOG_DIR", t.TempDir())
	t.Setenv("KUBECONFIG", "")
	oldLog := runLog
	runLog = nil
	defer func() {
		closeLog()
		runLog = oldLog
	}()

	used := false
	oldMachine := stoneMachineFor
	stoneMachineFor = func(_ *updateFlags, _ say.Reporter, kc, namespace string) stoneMachine {
		used = true
		if kc != kubeconfig || namespace != "seedbox" {
			t.Errorf("stone pass read kubeconfig %q, namespace %q; want %q, seedbox", kc, namespace, kubeconfig)
		}
		return stoneMachine{
			Floor:     update.InstallFloor,
			History:   update.FloorHistory,
			Installed: states("0.6.0"),
			Releases: func(context.Context, string) ([]release.Published, error) {
				return []release.Published{
					{Version: "0.8.32", MinBox: "0.8.32", UpgradeFrom: "0.6.0"},
					{Version: "0.8.36", MinBox: "0.8.32", UpgradeFrom: "0.6.0"},
				}, nil
			},
			Run: func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
				t.Error("update --check ran a stone")
				return nil
			},
		}
	}
	defer func() { stoneMachineFor = oldMachine }()

	runUpdate(context.Background(), []string{
		"--values", values,
		"--grant", grant,
		"--record", record,
		"--kubeconfig", kubeconfig,
		"--chart-version", "0.9.0",
		"--check", "--plain",
	})
	if !used {
		t.Fatal("update --check never ran the floor pass")
	}

	for path, want := range files {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s after update --check: %v", path, err)
		}
		if string(got) != want {
			t.Errorf("update --check changed %s:\ngot:\n%s\nwant:\n%s", path, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "update.json")); !os.IsNotExist(err) {
		t.Errorf("update --check wrote update.json beside the record: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(files) {
		t.Errorf("update --check left %d files in the record directory, want %d", len(entries), len(files))
	}
}
