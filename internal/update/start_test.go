package update

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/say"
	corev1 "k8s.io/api/core/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

func quickStart() StartWait {
	return StartWait{Budget: 50 * time.Millisecond, Pull: time.Millisecond, Poll: 5 * time.Millisecond, Report: &say.Plain{W: io.Discard}}
}

func TestStartedNamesTheInstancesThatCannotStart(t *testing.T) {
	now := time.Now()
	pod := func(name, app string, up bool, restarts int32, reason string) *corev1.Pod {
		return instancePod(name, app, up, now, restarts, now, reason)
	}
	seed := pod("lidarr", "lidarr", false, 0, "PodInitializing")
	seed.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "seed", RestartCount: 5}}
	cs := k8sfake.NewClientset(
		statefulSet("sonarr", "sonarr", 1, 1, 1, 1), pod("sonarr", "sonarr", true, 0, ""),
		statefulSet("sonarr-4k", "sonarr", 1, 1, 0, 1), pod("sonarr-4k", "sonarr", false, 3, "CrashLoopBackOff"),
		statefulSet("radarr", "radarr", 1, 1, 1, 1), pod("radarr", "radarr", true, 4, ""),
		statefulSet("plex", "plex", 1, 1, 0, 1), pod("plex", "plex", false, 0, "ImagePullBackOff"),
		statefulSet("lidarr", "lidarr", 1, 1, 0, 1), seed,
	)
	broken, slow, err := Started(t.Context(), NewWorkloadsFor("testbox", "s5n", cs).Instances, quickStart())
	if err != nil || slow {
		t.Fatalf("Started = slow %v, %v", slow, err)
	}
	want := []Broken{{App: "lidarr", Restarts: 5}, {App: "plex", Reason: "ImagePullBackOff"}, {App: "sonarr-4k", Restarts: 3}}
	if len(broken) != len(want) {
		t.Fatalf("broken = %+v, want %+v", broken, want)
	}
	for i := range want {
		if broken[i] != want[i] {
			t.Errorf("broken[%d] = %+v, want %+v", i, broken[i], want[i])
		}
	}
}

func TestStartedWaitsForASlowApp(t *testing.T) {
	reads := func(upAt int) func(context.Context) ([]Instance, error) {
		n := 0
		return func(context.Context) ([]Instance, error) {
			n++
			return []Instance{{App: "jellyfin", Name: "jellyfin", Ready: n >= upAt}}, nil
		}
	}
	for _, c := range []struct {
		name string
		upAt int
		slow bool
	}{{"ready all along", 1, false}, {"comes up", 3, true}, {"still starting at the deadline", 1000, false}} {
		if broken, slow, err := Started(t.Context(), reads(c.upAt), quickStart()); err != nil || slow != c.slow || len(broken) != 0 {
			t.Errorf("%s: %+v, slow %v, %v, want slow %v and nothing broken", c.name, broken, slow, err, c.slow)
		}
	}
	gone := errors.New("no answer")
	if _, _, err := Started(t.Context(), func(context.Context) ([]Instance, error) { return nil, gone }, quickStart()); !errors.Is(err, gone) {
		t.Errorf("a failed read ended %v", err)
	}
}
