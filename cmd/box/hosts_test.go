package main

import (
	"context"
	"errors"
	"testing"

	"github.com/swizzin/s5n/internal/release"
)

// A dropped name is worth Seerr's note only when it looks like one of its instances: box
// names one `seerr`, or `seerr-<suffix>` before the domain.
func TestASeerrHostIsRecognisedByName(t *testing.T) {
	for host, want := range map[string]bool{
		"seerr.box.example.com":          true,
		"seerr-jellyfin.box.example.com": true,
		"requests.box.example.com":       false,
		"plex.box.example.com":           false,
		"box.example.com":                false,
	} {
		if got := seerrName(host); got != want {
			t.Fatalf("seerrName(%q) = %v, want %v", host, got, want)
		}
	}
}

// updateHosts adds stale serving hosts to the missing ones update writes, once
// each and in the order the reads named them.
func TestUpdateHostsAddServingStaleCertificates(t *testing.T) {
	var got release.HostPlan
	a := updateHosts{
		missingFn: func(_ context.Context, plan release.HostPlan) ([]string, error) {
			got = plan
			return []string{"box.example.test"}, nil
		},
		staleFn: func(_ context.Context, plan release.HostPlan) ([]string, error) {
			if plan.Domain != got.Domain {
				t.Errorf("stale read plan = %+v, want the missing read's %+v", plan, got)
			}
			return []string{"sonarr.box.example.test", "box.example.test"}, nil
		},
	}
	plan := release.HostPlan{Domain: "box.example.test", Hosts: []string{"box.example.test", "sonarr.box.example.test"}}
	hosts, err := a.Missing(context.Background(), plan)
	if err != nil {
		t.Fatalf("Missing: %v", err)
	}
	want := []string{"box.example.test", "sonarr.box.example.test"}
	if len(hosts) != len(want) || hosts[0] != want[0] || hosts[1] != want[1] {
		t.Fatalf("Missing = %q, want %q", hosts, want)
	}

	a.staleFn = func(context.Context, release.HostPlan) ([]string, error) {
		return nil, errors.New("certificate read failed")
	}
	if _, err := a.Missing(context.Background(), plan); err == nil {
		t.Fatal("Missing hid a failed stale-certificate read")
	}
}
