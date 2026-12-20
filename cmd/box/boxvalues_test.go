package main

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// The login-skip list is read and written on every apply; a chart that cannot
// take it refuses in validation.
func TestDerivedValuesWriteTheBypass(t *testing.T) {
	peers := []any{map[string]any{"ipBlock": map[string]any{"cidr": "192.0.2.1/32"}}}
	asked := 0
	bypass := func() ([]string, error) {
		asked++
		return []string{"10.244.0.0/32", "10.244.0.2/31"}, nil
	}

	values, err := derivedValues(peers, bypass, noWarn(t))
	if err != nil {
		t.Fatal(err)
	}
	if asked != 1 {
		t.Fatalf("the login-skip list was read %d times, want once", asked)
	}
	apps, _ := values["apps"].(map[string]any)
	qb, _ := apps["qbittorrent"].(map[string]any)
	want := []any{"10.244.0.0/32", "10.244.0.2/31"}
	if !reflect.DeepEqual(qb["authBypass"], want) {
		t.Fatalf("apps.qbittorrent.authBypass = %v, want %v", qb["authBypass"], want)
	}
	np, _ := values["networkPolicy"].(map[string]any)
	if !reflect.DeepEqual(np["gatewayFrom"], peers) {
		t.Fatalf("networkPolicy.gatewayFrom = %v, want the Gateway's peers", np["gatewayFrom"])
	}
}

// A cluster that names no pod network still writes an empty bypass and warns:
// the key stays current shape so an older schema refuses it.
func TestDerivedValuesWriteAnEmptyBypassWhenThereIsNone(t *testing.T) {
	var warned []string
	values, err := derivedValues(nil, func() ([]string, error) {
		return nil, nil
	}, func(s string) { warned = append(warned, s) })
	if err != nil {
		t.Fatal(err)
	}
	apps, _ := values["apps"].(map[string]any)
	qb, _ := apps["qbittorrent"].(map[string]any)
	if got, ok := qb["authBypass"].([]any); !ok || len(got) != 0 {
		t.Fatalf("apps.qbittorrent.authBypass = %v, want an empty list", qb["authBypass"])
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "qBittorrent") || !strings.Contains(warned[0], "pod network") {
		t.Fatalf("warnings = %q, want one naming qBittorrent and the missing pod network", warned)
	}
}

// noWarn fails the test on any warning.
func noWarn(t *testing.T) func(string) {
	t.Helper()
	return func(s string) { t.Errorf("unexpected warning: %s", s) }
}

func TestDerivedValuesNameTheBypassRefusal(t *testing.T) {
	_, err := derivedValues(nil, func() ([]string, error) {
		return nil, errors.New("list Nodes: refused")
	}, noWarn(t))
	if err == nil || !strings.Contains(err.Error(), "apps.qbittorrent.authBypass") {
		t.Fatalf("error = %v, want it to name the value", err)
	}
}
