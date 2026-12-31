package main

import (
	"context"
	"strings"
	"testing"

	"helm.sh/helm/v4/pkg/release/common"
	v1release "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage"
	"helm.sh/helm/v4/pkg/storage/driver"

	"github.com/swizzin/s5n/internal/kube"
	"github.com/swizzin/s5n/internal/procid"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/update"
)

func TestStatusNamesTheCommandThatDidNotFinish(t *testing.T) {
	for command, finish := range map[string]string{release.CommandApply: "$ sudo box apply", release.CommandUpdate: "$ sudo box update"} {
		f := statusTest()
		f.Apps = []update.Instance{{App: "sonarr", Name: "sonarr", Ready: true, Scaled: true, StoppedToCopy: true}}
		before := statusProblemCount(f)
		f.Unfinished = release.Unfinished{Command: command}
		screen := statusScreenText(f)
		if statusCode(f) != 1 || statusProblemCount(f) != before+1 {
			t.Errorf("%s: code %d, %d problems, want 1 and %d", command, statusCode(f), statusProblemCount(f), before+1)
		}
		if !strings.Contains(screen, "box "+command+" interrupted") {
			t.Errorf("%s: the screen doesn't say so:\n%s", command, screen)
		}
		if got := strings.Count(screen, "$ sudo box "); got != strings.Count(screen, finish) || got < 2 {
			t.Errorf("%s: a row names another command than %q:\n%s", command, finish, screen)
		}
	}
}

func TestStatusIsQuietWhileTheApplyRuns(t *testing.T) {
	b := newApplyBox(t)
	if err := b.apply(t, "apps: {plex: {enabled: true}}\n"); err != nil {
		t.Fatalf("install: %v\n%s", err, b.out)
	}
	for id, want := range map[string]string{procid.This(): "", "boot.1.1": release.CommandApply} {
		facts, err := readStatus(t.Context(), &statusFlags{record: &b.record, grantPath: b.flags.grantPath, valuesPath: b.flags.valuesPath}, t.TempDir(), statusSources{
			StatFS: func(string) (int64, int64, error) { return 100, 50, nil },
			Cluster: func(context.Context, string) (clusterFacts, error) {
				return clusterFacts{Release: release.ReleaseState{Unfinished: release.Unfinished{Command: release.CommandApply, Running: procid.Running(id)}}}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if facts.Unfinished.Command != want {
			t.Errorf("process %q: status names %q, want %q", id, facts.Unfinished.Command, want)
		}
	}
}

func TestApplyWithNoChangesFinishesAKilledApply(t *testing.T) {
	const values = "apps: {plex: {enabled: true}}\n"
	b := newApplyBox(t)
	if err := b.apply(t, values); err != nil {
		t.Fatalf("install: %v\n%s", err, b.out)
	}
	b.killedUpdate(t, "", map[string]string{"box.s5n/process": "boot.1.1"})
	b.lock(t)
	state, err := b.installed(t.Context())
	if err != nil || state.Unfinished.Command != release.CommandApply {
		t.Fatalf("the killed apply reads as %+v, %v", state.Unfinished, err)
	}
	b.out.Reset()
	if err := b.apply(t, values); err != nil {
		t.Fatalf("apply: %v\n%s", err, b.out)
	}
	if !strings.Contains(b.out.String(), "will finish installing ") {
		t.Errorf("apply doesn't say what it finishes:\n%s", b.out)
	}
	if state, err = b.installed(t.Context()); err != nil || state.Unfinished != (release.Unfinished{}) {
		t.Fatalf("after apply the release is still %+v, %v\n%s", state.Unfinished, err, b.out)
	}
	cs, err := kube.Clientset(*b.flags.kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	last, err := storage.Init(driver.NewSecrets(cs.CoreV1().Secrets("testbox"))).Last(release.ReleaseName)
	if err != nil {
		t.Fatal(err)
	}
	rel := last.(*v1release.Release)
	if rel.Info.Status != common.StatusDeployed || rel.Labels["box.s5n/process"] != procid.This() {
		t.Errorf("revision %d is %s by %q, want deployed by this process", rel.Version, rel.Info.Status, rel.Labels["box.s5n/process"])
	}
	b.out.Reset()
	if err := b.apply(t, values); err != nil || !strings.Contains(b.out.String(), "nothing to change") {
		t.Errorf("the next apply still has work: %v\n%s", err, b.out)
	}
}

func TestStatusIsQuietWhileAnOlderBoxUpdates(t *testing.T) {
	b := newApplyBox(t)
	if err := b.apply(t, "apps: {plex: {enabled: true}}\n"); err != nil {
		t.Fatalf("install: %v\n%s", err, b.out)
	}
	for process, want := range map[string]string{"": "", "boot.1.1": release.CommandUpdate} {
		labels := map[string]string{"box.s5n/update": "true"}
		if process != "" {
			labels["box.s5n/process"] = process
		}
		b.killedUpdate(t, "", labels)
		o := &statusFlags{record: &b.record, grantPath: b.flags.grantPath, valuesPath: b.flags.valuesPath, kubeconfig: b.flags.kubeconfig}
		facts, err := readStatus(t.Context(), o, t.TempDir(), statusSources{Cluster: clusterReader(o), StatFS: func(string) (int64, int64, error) { return 100, 50, nil }})
		if err != nil || facts.Unreachable {
			t.Fatalf("status: unreachable %v, %v", facts.Unreachable, err)
		}
		if facts.Unfinished.Command != want {
			t.Errorf("process %q: status names %q, want %q", process, facts.Unfinished.Command, want)
		}
	}
}

func TestApplyWithoutTheUsersLockAfterAKilledApply(t *testing.T) {
	const values = "apps: {plex: {enabled: true}}\n"
	for process, want := range map[string]string{"boot.1.1": "will finish installing ", "": "nothing to change"} {
		b := newApplyBox(t)
		if err := b.apply(t, values); err != nil {
			t.Fatalf("install: %v\n%s", err, b.out)
		}
		b.killedUpdate(t, "", map[string]string{"box.s5n/process": process})
		b.out.Reset()
		if err := b.apply(t, values); err != nil || !strings.Contains(b.out.String(), want) {
			t.Errorf("process %q: apply = %v, want %q\n%s", process, err, want, b.out)
		}
	}
}
