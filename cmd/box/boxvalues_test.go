package main

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

const (
	schemaWithBypass    = `{"properties":{"apps":{"properties":{"qbittorrent":{"properties":{"authBypass":{"type":"array"}}}}}}}`
	schemaWithoutBypass = `{"properties":{"apps":{"properties":{"qbittorrent":{"properties":{"port":{"type":"integer"}}}}}}}`
)

// A release from before the key gets no such value: box applies the releases it
// was built for, and one of them would refuse the whole render.
func TestDerivedValuesAskForTheBypassOnlyWhereTheReleaseDeclaresIt(t *testing.T) {
	peers := []any{map[string]any{"ipBlock": map[string]any{"cidr": "192.0.2.1/32"}}}
	asked := 0
	bypass := func() ([]string, error) {
		asked++
		return []string{"10.244.0.0/32", "10.244.0.2/31"}, nil
	}

	old, err := derivedValues([]byte(schemaWithoutBypass), peers, bypass)
	if err != nil {
		t.Fatal(err)
	}
	if asked != 0 {
		t.Fatalf("the login-skip list was read for a release that does not declare it (%d reads)", asked)
	}
	if _, ok := old["apps"]; ok {
		t.Fatalf("a release without the key was handed one: %v", old)
	}
	np, _ := old["networkPolicy"].(map[string]any)
	if !reflect.DeepEqual(np["gatewayFrom"], peers) {
		t.Fatalf("networkPolicy.gatewayFrom = %v, want the Gateway's peers", np["gatewayFrom"])
	}

	current, err := derivedValues([]byte(schemaWithBypass), peers, bypass)
	if err != nil {
		t.Fatal(err)
	}
	if asked != 1 {
		t.Fatalf("the login-skip list was read %d times, want once", asked)
	}
	apps, _ := current["apps"].(map[string]any)
	qb, _ := apps["qbittorrent"].(map[string]any)
	want := []any{"10.244.0.0/32", "10.244.0.2/31"}
	if !reflect.DeepEqual(qb["authBypass"], want) {
		t.Fatalf("apps.qbittorrent.authBypass = %v, want %v", qb["authBypass"], want)
	}
}

// A cluster that names no pod network leaves the chart's default list alone.
func TestDerivedValuesLeaveTheBypassOutWhenThereIsNone(t *testing.T) {
	values, err := derivedValues([]byte(schemaWithBypass), nil, func() ([]string, error) {
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := values["apps"]; ok {
		t.Fatalf("an empty login-skip list was written: %v", values)
	}
}

func TestDerivedValuesNameTheBypassRefusal(t *testing.T) {
	_, err := derivedValues([]byte(schemaWithBypass), nil, func() ([]string, error) {
		return nil, errors.New("list Nodes: refused")
	})
	if err == nil || !strings.Contains(err.Error(), "apps.qbittorrent.authBypass") {
		t.Fatalf("error = %v, want it to name the value", err)
	}
}
