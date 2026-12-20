package apply

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
)

func writeSimulatedState(t *testing.T, configRoot, raw, renamed string) {
	t.Helper()
	dir := stateDir(configRoot, PlanID([]byte(raw)))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	st := State{Plan: PlanDigest([]byte(raw)), Renamed: []string{renamed}}
	rawState, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, stateFileName), rawState, 0o600); err != nil {
		t.Fatal(err)
	}
}

func nestedRecoveryFixture(t *testing.T) (*fixture, *plan.Plan, []byte) {
	t.Helper()
	f := newFixture(t)
	doc := strings.Replace(f.doc, "version: 2\ndata:\n  root: "+f.dataRoot+"\n  downloads: Downloads\n  media: media\n",
		"version: 3\ndata:\n  - root: "+f.root+"\n    downloads: data/Downloads\n    media: data/media\n    folders:\n      - from: TV\n        to: tv\n", 1)
	doc = strings.Replace(doc, "    namespace: media\n    ports: [8989]\n", "    namespace: media\n    category: tv\n    ports: [8989]\n", 1)
	if doc == f.doc {
		t.Fatal("the fixture plan did not change")
	}
	f.doc = doc
	p, raw := f.plan()
	return f, p, raw
}

// A widened root nests the library at data/media; recovery works when the
// contract rename has run and the library rename is done but unrecorded.
func TestRecoveryAfterUnrecordedNestedLibraryRename(t *testing.T) {
	for _, tc := range []struct {
		name   string
		nested bool
	}{
		{"flat", false},
		{"nested", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			root, media, downloads, recorded := f.dataRoot, "media", "Downloads", "media"
			mediaDir := filepath.Join(f.root, "data", "media")
			if tc.nested {
				root = f.root
				media = "data/media"
				downloads = "data/Downloads"
				recorded = "data/media"
			}
			if err := os.MkdirAll(filepath.Join(mediaDir, "TV", "Show"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(mediaDir, "TV", "Show", "ep.mkv"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			doc := strings.Replace(f.doc, "version: 2\ndata:\n  root: "+f.dataRoot+"\n  downloads: Downloads\n  media: media\n",
				"version: 3\ndata:\n  - root: "+root+"\n    downloads: "+downloads+"\n    media: "+media+"\n    folders:\n      - from: TV\n        to: tv\n", 1)
			doc = strings.Replace(doc, "    namespace: media\n    ports: [8989]\n", "    namespace: media\n    category: tv\n    ports: [8989]\n", 1)
			if doc == f.doc {
				t.Fatal("the fixture plan did not change")
			}
			f.doc = doc
			p, raw := f.plan()
			env := f.env(&fakeValues{}, &fakeOwned{}, yes(t, &Summary{}))
			env.DataRoot = root
			writeSimulatedState(t, f.configRoot, string(raw), recorded)
			renamedTo := mediaDir
			if tc.nested {
				renamedTo = filepath.Join(f.root, "media")
				if err := os.Rename(mediaDir, renamedTo); err != nil {
					t.Fatalf("rename contract media: %v", err)
				}
			}
			if err := os.Rename(filepath.Join(renamedTo, "TV"), filepath.Join(renamedTo, "tv")); err != nil {
				t.Fatal(err)
			}
			if err := Preflight(p, raw, env); err != nil {
				t.Errorf("preflight refused recovery: %v", err)
			}
			if _, err := Run(context.Background(), p, raw, env); err != nil {
				t.Errorf("Run refused recovery: %v", err)
			}
		})
	}
}

// A previous run renamed the nested contract directory and crashed before
// recording it; preflight leaves it to renameData, which records it as done.
func TestPreflightAcceptsUnrecordedNestedContractRename(t *testing.T) {
	for _, dir := range []string{"Downloads", "media"} {
		t.Run(dir, func(t *testing.T) {
			f, p, raw := nestedRecoveryFixture(t)
			if err := os.MkdirAll(filepath.Join(f.root, "data", "media", "TV"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.root, "data", "media", "TV", "Show.mkv"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(f.root, "data", dir), filepath.Join(f.root, strings.ToLower(dir))); err != nil {
				t.Fatal(err)
			}
			env := f.env(&fakeValues{}, &fakeOwned{}, yes(t, &Summary{}))
			env.DataRoot = f.root
			if err := Preflight(p, raw, env); err != nil {
				t.Errorf("preflight refused recovery: %v", err)
			}
			if _, err := Run(context.Background(), p, raw, env); err != nil {
				t.Errorf("Run: %v", err)
			}
		})
	}
}

// A mismatched grant mount's refusal names commands configure accepts: a
// same-name repath drops first then grants, and a same-path other name drops
// that mount and grants this one in one run.
func TestPreflightMountRefusalNamesWorkableCommands(t *testing.T) {
	cases := []struct {
		name, root string
		have       map[string]string
		want       []string
	}{
		{"same name wrong path", "/mnt/new", map[string]string{"disk2": "/mnt/old"},
			[]string{"`sudo box configure --mount disk2=`", "`sudo box configure --mount disk2=/mnt/new`"}},
		{"same path other name", "/mnt/disk2", map[string]string{"hd": "/mnt/disk2"},
			[]string{"`sudo box configure --mount hd= --mount disk2=/mnt/disk2`"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			doc := strings.Replace(f.doc, "version: 2\ndata:\n  root: "+f.dataRoot+"\n  downloads: Downloads\n  media: media\n",
				"version: 3\ndata:\n  - root: "+f.dataRoot+"\n    downloads: Downloads\n    media: media\n  - root: "+tc.root+"\n    mount: disk2\n", 1)
			p, err := plan.Parse([]byte(doc))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			env := f.env(&fakeValues{}, &fakeOwned{}, yes(t, &Summary{}))
			env.Mounts = tc.have
			err = Preflight(p, []byte(doc), env)
			if err == nil {
				t.Fatal("preflight accepted a mismatched mount")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal = %v, want %q", err, want)
				}
			}
		})
	}
}
