package bundle

// step_test.go: the hook a caller reports each app through while a snapshot is
// written: one start and one finish per config, the failing app named, and the
// archive's own close reported once it is reached.

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/archive"
)

// steps is what a hook was told, in the order the writer told it.
type steps struct {
	started  []string
	finished []string
	errs     map[string]error
	sealed   int
	sealErr  error
}

func newSteps() *steps { return &steps{errs: map[string]error{}} }

func (s *steps) step(instance string) func(error) {
	s.started = append(s.started, instance)
	return func(err error) {
		s.finished = append(s.finished, instance)
		s.errs[instance] = err
	}
}

func (s *steps) seal() func(error) {
	return func(err error) {
		s.sealed++
		s.sealErr = err
	}
}

func TestWriteReportsEachAppAsItIsCopied(t *testing.T) {
	seen := newSteps()
	path := filepath.Join(t.TempDir(), "a.tar.gz")
	if _, err := Write(path, Snapshot{
		Mode: archive.ModeFinal,
		Plan: []byte(testPlan),
		Configs: []Config{
			{Instance: "qbittorrent", Dir: tree(t)},
			{Instance: "sonarr", Dir: tree(t)},
		},
		Step: seen.step,
		Seal: seen.seal,
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	want := []string{"qbittorrent", "sonarr"}
	if strings.Join(seen.started, ",") != strings.Join(want, ",") {
		t.Errorf("the hook was started for %v, want %v", seen.started, want)
	}
	if strings.Join(seen.finished, ",") != strings.Join(want, ",") {
		t.Errorf("the hook was finished for %v, want %v", seen.finished, want)
	}
	for _, instance := range want {
		if err := seen.errs[instance]; err != nil {
			t.Errorf("%s finished with %v, want the copy it made", instance, err)
		}
	}
	// The archive's close is the sync of everything written, and it is reported
	// after the last app.
	if seen.sealed != 1 || seen.sealErr != nil {
		t.Errorf("the close was reported %d times (error %v), want once, well", seen.sealed, seen.sealErr)
	}
}

func TestWriteTellsTheHookWhichAppFailed(t *testing.T) {
	for _, tt := range []struct {
		name string
		c    Config
		want string
	}{
		{
			name: "state the tree must hold and does not",
			c:    Config{Instance: "sonarr", Dir: tree(t), Required: []string{"state.db"}},
			want: "has no state.db",
		},
		{
			name: "a left-out path that is a file",
			c:    Config{Instance: "sonarr", Dir: tree(t), Skip: []string{"config.xml"}},
			want: "not a directory",
		},
		{
			name: "a named file the config must carry and does not",
			c:    Config{Instance: "sonarr", Dir: tree(t), Files: []File{{Path: "state.db", Required: true}}},
			want: "carries only the files it names",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			seen := newSteps()
			path := filepath.Join(t.TempDir(), "a.tar.gz")
			_, err := Write(path, Snapshot{
				Mode:    archive.ModeFinal,
				Plan:    []byte(testPlan),
				Configs: []Config{{Instance: "qbittorrent", Dir: tree(t)}, tt.c},
				Step:    seen.step,
				Seal:    seen.seal,
			})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Write error = %v, want it to name %q", err, tt.want)
			}
			// The app before it finished well, the failing one was told what
			// stopped it, and the archive was never closed.
			if got := strings.Join(seen.finished, ","); got != "qbittorrent,sonarr" {
				t.Errorf("the hook was finished for %q, want both in order", got)
			}
			if seen.errs["qbittorrent"] != nil {
				t.Errorf("qbittorrent finished with %v, want the copy it made", seen.errs["qbittorrent"])
			}
			failed := seen.errs["sonarr"]
			if failed == nil {
				t.Fatal("the failing app finished with no error")
			}
			if !strings.Contains(failed.Error(), tt.want) {
				t.Errorf("the hook was told %q, want the error that stopped the write", failed)
			}
			if seen.sealed != 0 {
				t.Errorf("the close was reported %d times, and the write stopped before it", seen.sealed)
			}
		})
	}
}
