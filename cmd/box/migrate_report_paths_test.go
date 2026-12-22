package main

import (
	"bytes"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
)

func TestARuleEveryAppHasIsOneRow(t *testing.T) {
	shared := plan.PathRule{From: "/home/alice/torrents", To: "/data/downloads"}
	p := &plan.Plan{Apps: map[string]plan.App{
		"radarr": {Paths: []plan.PathRule{shared}},
		"sonarr": {Paths: []plan.PathRule{shared, {From: "/tv", To: "/data/media/tv"}}},
	}}
	rows := pathReportRows(p)
	if len(rows) != 2 || rows[0].Name != "every app /home/alice/torrents" || rows[1].Name != "sonarr /tv" {
		t.Errorf("rows = %+v", rows)
	}
}

func TestCtrlCSaysHowToGoOn(t *testing.T) {
	var out bytes.Buffer
	sayHowToGoOn(&out, "/var/lib/s5n/migrate/final.tar.gz", true)
	want := `! stopped before the end. To carry on:
  $ sudo box migrate apply /var/lib/s5n/migrate/final.tar.gz
· to go back to swizzin instead:
  $ sudo box migrate apply --rollback /var/lib/s5n/migrate/final.tar.gz
`
	if out.String() != want {
		t.Errorf("Ctrl-C prints:\n%s\nwant:\n%s", out.String(), want)
	}
}
