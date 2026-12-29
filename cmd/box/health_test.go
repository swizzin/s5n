package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/attention"
	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/notice"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/snapshot"
	"github.com/swizzin/s5n/internal/update"
)

// healthState is update.json for a health test.
type healthState struct {
	state update.State
	saves int
	load  error
}

func (s *healthState) Load() (update.State, error) {
	if s.load != nil {
		return update.State{}, s.load
	}
	return s.state, nil
}

func (s *healthState) Save(state update.State) error {
	s.saves++
	s.state = state
	return nil
}

// receiver is one httptest server that records the notices posted to it.
type receiver struct {
	url  string
	got  []notice.Notice
	seen int
}

func newReceiver(t *testing.T) *receiver {
	t.Helper()
	r := &receiver{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		var n notice.Notice
		if err := json.Unmarshal(body, &n); err != nil {
			t.Errorf("the body is not a notice: %v\n%s", err, body)
		}
		r.got = append(r.got, n)
		r.seen++
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	r.url = srv.URL + "/hook?token=s3cret"
	return r
}

// healthHarness is one health read wired to a fake reading and a real receiver.
func healthHarness(t *testing.T, state *healthState, now map[string]update.AppHealth, rec *receiver) (healthRead, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	return healthRead{
		Read:       func(context.Context) (map[string]update.AppHealth, error) { return now, nil },
		State:      state,
		Poster:     notice.Poster{URL: rec.url, Client: &http.Client{Timeout: 5 * time.Second}},
		Options:    notice.Options{Box: "box.example.com", Seedbox: "seedbox"},
		Out:        &say.Plain{W: &buf},
		ConfigRoot: t.TempDir(),
	}, &buf
}

func TestAHealthFlipPostsOneNotice(t *testing.T) {
	state := &healthState{state: update.State{
		LastCheck: time.Date(2026, 11, 15, 3, 0, 0, 0, time.UTC),
		Health: map[string]update.AppHealth{
			"sonarr": {Ready: true},
			"radarr": {Ready: false, Reason: "not ready"},
		},
	}}
	rec := newReceiver(t)
	now := map[string]update.AppHealth{
		"sonarr": {Ready: false, Reason: "restarting, 4 restarts"},
		"radarr": {Ready: false, Reason: "not ready"},
	}
	h, out := healthHarness(t, state, now, rec)
	h.run(context.Background())

	if rec.seen != 1 {
		t.Fatalf("posted %d notices, want one for the app that changed: %q", rec.seen, out)
	}
	got := rec.got[0]
	if got.Event != notice.EventUnhealthy || len(got.Apps) != 1 || got.Apps[0].App != "sonarr" {
		t.Fatalf("notice = %+v, want sonarr unhealthy", got)
	}
	if !strings.Contains(got.Text, "sonarr is not ready (restarting, 4 restarts)") {
		t.Fatalf("text = %q", got.Text)
	}
	if !strings.Contains(got.Text, "box logs sonarr") {
		t.Fatalf("text = %q, want the logs named for an app box has no copy of", got.Text)
	}
	if state.saves != 1 || state.state.Health["sonarr"].Ready || state.state.Health["sonarr"].Reason != "restarting, 4 restarts" {
		t.Fatalf("saved %d times with %+v, want the new reading", state.saves, state.state.Health)
	}
	if !state.state.LastCheck.Equal(time.Date(2026, 11, 15, 3, 0, 0, 0, time.UTC)) {
		t.Fatalf("LastCheck moved to %v: a health read checks nothing", state.state.LastCheck)
	}
}

func TestTheFirstReadingIsSilent(t *testing.T) {
	state := &healthState{}
	rec := newReceiver(t)
	h, _ := healthHarness(t, state, map[string]update.AppHealth{
		"sonarr": {Ready: false, Reason: "not ready"},
		"radarr": {Ready: true},
	}, rec)
	h.run(context.Background())
	if rec.seen != 0 {
		t.Fatalf("a first reading posted %d notices", rec.seen)
	}
	if len(state.state.Health) != 2 {
		t.Fatalf("the first reading was not recorded: %+v", state.state.Health)
	}
}

func TestACloudOfFlipsPostsInAppOrder(t *testing.T) {
	state := &healthState{state: update.State{Health: map[string]update.AppHealth{
		"autobrr": {Ready: false, Reason: "not ready"},
		"plex":    {Ready: false, Reason: "not ready"},
		"sonarr":  {Ready: true},
	}}}
	rec := newReceiver(t)
	h, _ := healthHarness(t, state, map[string]update.AppHealth{
		"autobrr": {Ready: true},
		"plex":    {Ready: true},
		"sonarr":  {Ready: true},
	}, rec)
	h.run(context.Background())
	if len(rec.got) != 2 {
		t.Fatalf("posted %d notices, want two", len(rec.got))
	}
	if rec.got[0].Apps[0].App != "autobrr" || rec.got[1].Apps[0].App != "plex" {
		t.Fatalf("order = %s, %s", rec.got[0].Apps[0].App, rec.got[1].Apps[0].App)
	}
	if rec.got[0].Event != notice.EventHealthy {
		t.Fatalf("event = %q, want healthy", rec.got[0].Event)
	}
}

func TestTheRollbackCommandNeedsASnapshotFromTheLastStep(t *testing.T) {
	root := t.TempDir()
	step := "0.5.1-0.5.2-20261115T031500Z"
	if err := os.MkdirAll(filepath.Join(root, ".box", "snapshots", step, "radarr"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".box", "snapshots", step, "radarr", snapshot.ManifestName), []byte(`{"app":"radarr","image":{"repository":"registry.example.com/seedbox/radarr","tag":"6.0.0","digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},"movedTo":{"repository":"registry.example.com/seedbox/radarr","tag":"6.0.1","digest":"sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},"globs":["config.xml"],"files":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	state := update.State{LastStep: &update.StepRecord{From: "0.5.1", To: "0.5.2", Moved: []string{"radarr"}}}
	h := healthRead{ConfigRoot: root}

	if got := h.command("radarr", state); got != "box rollback radarr" {
		t.Fatalf("command = %q, want the rollback for an app with this step's copy", got)
	}
	h.Values = map[string]any{"apps": map[string]any{"radarr": map[string]any{"image": map[string]any{"digest": "sha256:aa"}}}}
	if got := h.command("radarr", state); got != "box rollback radarr --pin" {
		t.Fatalf("command = %q, want --pin: a rollback refuses a pinned app without it", got)
	}
	h.Values = nil
	// An app that did not move, one the step already put back, and one whose
	// newest copy is an older step's all keep the logs.
	for _, c := range []struct {
		name  string
		app   string
		state update.State
	}{
		{"did not move", "sonarr", state},
		{"was already put back", "radarr", update.State{LastStep: &update.StepRecord{From: "0.5.1", To: "0.5.2", Moved: []string{"radarr"}, RolledBack: []string{"radarr"}}}},
		{"no step at all", "radarr", update.State{}},
		{"another step's copy", "radarr", update.State{LastStep: &update.StepRecord{From: "0.4.0", To: "0.5.0", Moved: []string{"radarr"}}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			want := "box logs " + c.app
			if got := h.command(c.app, c.state); got != want {
				t.Fatalf("command = %q, want %q", got, want)
			}
		})
	}
}

func TestTheRollbackCommandIsNotNamedAfterARollbackByHand(t *testing.T) {
	const (
		repo = "registry.example.com/seedbox/radarr"
		old  = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		next = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		step = "0.5.1-0.5.2-20261115T031500Z"
	)
	pinned := func(image map[string]any) map[string]any {
		return map[string]any{"apps": map[string]any{"radarr": map[string]any{"image": image}}}
	}
	for _, c := range []struct {
		name   string
		held   string
		values map[string]any
		want   string
	}{
		{name: "not rolled back", want: "box rollback radarr"},
		{name: "rolled back", held: step, want: "box logs radarr"},
		{name: "rolled back from an older update", held: "0.5.0-0.5.1-20261101T031500Z", want: "box rollback radarr"},
		{name: "rolled back with --pin", values: pinned(map[string]any{"tag": "6.0", "digest": old}), want: "box logs radarr"},
		{name: "pinned to the new image", values: pinned(map[string]any{"digest": next}), want: "box rollback radarr --pin"},
		{name: "pinned to a tag that was rebuilt", values: pinned(map[string]any{"tag": "6.0"}), want: "box rollback radarr --pin"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".box", "snapshots", step, "radarr")
			if err := os.MkdirAll(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			manifest := `{"app":"radarr","image":{"repository":"` + repo + `","tag":"6.0","digest":"` + old + `"},"movedTo":{"repository":"` + repo + `","tag":"6.0","digest":"` + next + `"},"globs":["config.xml"],"files":[]}`
			if err := os.WriteFile(filepath.Join(dir, snapshot.ManifestName), []byte(manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			if c.held != "" {
				if err := snapshot.SaveHolds(root, []snapshot.Hold{{
					App: "radarr", Snapshot: c.held, By: snapshot.ByRollback, Since: time.Now(),
					At:       snapshot.ImageRef{Repository: repo, Tag: "6.0", Digest: old},
					Avoiding: snapshot.ImageRef{Repository: repo, Tag: "6.0", Digest: next},
				}}); err != nil {
					t.Fatal(err)
				}
			}
			h := healthRead{ConfigRoot: root, Values: c.values}
			state := update.State{LastStep: &update.StepRecord{From: "0.5.1", To: "0.5.2", Moved: []string{"radarr"}}}
			if got := h.command("radarr", state); got != c.want {
				t.Errorf("command = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAHealthReadThatFailsIsOneLine(t *testing.T) {
	state := &healthState{state: update.State{Health: map[string]update.AppHealth{"sonarr": {Ready: true}}}}
	var buf bytes.Buffer
	h := healthRead{
		Read: func(context.Context) (map[string]update.AppHealth, error) {
			return nil, errors.New("the cluster did not answer")
		},
		State: state,
		Out:   &say.Plain{W: &buf},
	}
	h.run(context.Background())
	if !strings.Contains(buf.String(), "not checking on the apps: the cluster did not answer") {
		t.Fatalf("output = %q", buf.String())
	}
	if state.saves != 0 {
		t.Fatal("a failed read overwrote the last reading")
	}
}

func TestANoticeThatCannotBePostedStillRecordsTheFlip(t *testing.T) {
	state := &healthState{state: update.State{Health: map[string]update.AppHealth{"sonarr": {Ready: true}}}}
	var buf bytes.Buffer
	h := healthRead{
		Read: func(context.Context) (map[string]update.AppHealth, error) {
			return map[string]update.AppHealth{"sonarr": {Ready: false}}, nil
		},
		State:   state,
		Poster:  notice.Poster{URL: "http://127.0.0.1:1/services/T00/B00/s3cret", Client: &http.Client{Timeout: 2 * time.Second}},
		Out:     &say.Plain{W: &buf},
		Options: notice.Options{Box: "box.example.com"},
	}
	h.run(context.Background())
	if !strings.Contains(buf.String(), "posting a notice") {
		t.Fatalf("output = %q, want a warning about the notice", buf.String())
	}
	for _, secret := range []string{"services/T00/B00", "s3cret"} {
		if strings.Contains(buf.String(), secret) {
			t.Fatalf("the warning prints the address: %q", buf.String())
		}
	}
	if state.saves != 1 || state.state.Health["sonarr"].Ready {
		t.Fatal("the flip was not recorded after a failed post")
	}
}

func TestNoticeFromMapsEveryEvent(t *testing.T) {
	o := notice.Options{Box: "box.example.com", Seedbox: "seedbox"}
	got := noticeFrom(o, update.Notice{
		Event: update.EventRolledBack, Name: "s5n", From: "0.5.1", To: "0.5.2",
		Apps: []update.AppChange{{App: "radarr", From: "6.3", To: "6.4"}},
	})
	if got.Event != notice.EventRolledBack || !strings.Contains(got.Text, "radarr rolled back from 6.4 to 6.3") {
		t.Fatalf("rolled-back notice = %+v", got)
	}
	got = noticeFrom(o, update.Notice{
		Event: update.EventUpdated, Name: "s5n", From: "0.5.1", To: "0.5.2",
		Apps: []update.AppChange{{App: "sonarr", From: "4.0.14", To: "4.0.15"}},
	})
	if got.Text != "box.example.com: s5n 0.5.1 → 0.5.2 (sonarr 4.0.14 → 4.0.15)" {
		t.Fatalf("updated notice = %q", got.Text)
	}
}

// healthRecord is the box's attention record kept in the test: what is open, how
// often it was written, and the failure a test wants.
type healthRecord struct {
	open  []attention.Notice
	saves int
	err   error
}

func (r *healthRecord) Load(context.Context) ([]attention.Notice, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.open, nil
}

func (r *healthRecord) Save(_ context.Context, notices []attention.Notice) error {
	r.saves++
	r.open = notices
	return nil
}

func healthRecordHarness(t *testing.T, state *healthState, now map[string]update.AppHealth, rec *healthRecord) healthRead {
	t.Helper()
	receiver := newReceiver(t)
	h, _ := healthHarness(t, state, now, receiver)
	h.Attention = attention.Recorder{Writer: rec}
	h.Now = func() time.Time { return time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC) }
	return h
}

// A box that was already unhealthy when this landed has no flip to post, and the
// dashboard must still show it: the record reconciles from the reading.
func TestAnAppThatWasAlreadyNotReadyIsStillRecorded(t *testing.T) {
	state := &healthState{state: update.State{Health: map[string]update.AppHealth{
		"sonarr": {Ready: true},
		"radarr": {Ready: false, Reason: "restarting, 4 restarts"},
	}}}
	rec := &healthRecord{}
	now := map[string]update.AppHealth{
		"sonarr": {Ready: true},
		"radarr": {Ready: false, Reason: "restarting, 4 restarts"},
	}
	h := healthRecordHarness(t, state, now, rec)
	h.run(context.Background())

	if len(rec.open) != 1 {
		t.Fatalf("the record holds %+v, want one condition", rec.open)
	}
	got := rec.open[0]
	if got.ID != "unhealthy:radarr" || got.Event != notice.EventUnhealthy {
		t.Errorf("recorded %+v, want unhealthy:radarr", got)
	}
	// The banner and the webhook say the same thing, so the record carries the
	// notice's own sentence and command, without the box's name.
	want := notice.Health(h.Options, "radarr", false, "restarting, 4 restarts", "box logs radarr")
	if got.Text != want.Bare {
		t.Errorf("text = %q, want the notice's sentence %q", got.Text, want.Bare)
	}
	if got.Command != want.Command {
		t.Errorf("command = %q, want %q", got.Command, want.Command)
	}
	if !got.Since.Equal(time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("since = %s, want this wake's clock", got.Since)
	}
}

// A reading clears what it does not confirm: the app is ready again, or the box
// no longer runs it.
func TestAReadyOrRemovedAppClearsItsCondition(t *testing.T) {
	rec := &healthRecord{open: []attention.Notice{
		{ID: "unhealthy:radarr", Event: "unhealthy", Text: "radarr is not ready", Since: time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC)},
		{ID: "unhealthy:sonarr", Event: "unhealthy", Text: "sonarr is not ready", Since: time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC)},
		{ID: "stopped", Event: "stopped", Text: "s5n 0.5.1 → 0.5.2 stopped", Since: time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC)},
	}}
	state := &healthState{}
	now := map[string]update.AppHealth{"radarr": {Ready: true}}
	h := healthRecordHarness(t, state, now, rec)
	h.run(context.Background())

	if len(rec.open) != 1 || rec.open[0].ID != "stopped" {
		t.Fatalf("the record holds %+v, want the stopped condition alone", rec.open)
	}
}

// A condition does not move its start time every wake.
func TestAnOpenConditionKeepsWhenItStarted(t *testing.T) {
	since := time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC)
	rec := &healthRecord{open: []attention.Notice{{ID: "unhealthy:radarr", Event: "unhealthy", Text: "radarr is not ready", Since: since}}}
	state := &healthState{}
	now := map[string]update.AppHealth{"radarr": {Ready: false, Reason: "restarting"}}
	h := healthRecordHarness(t, state, now, rec)
	h.run(context.Background())

	if len(rec.open) != 1 || !rec.open[0].Since.Equal(since) {
		t.Fatalf("the record holds %+v, want the same start time %s", rec.open, since)
	}
	if rec.saves != 1 {
		t.Errorf("the record was written %d times, want one refresh", rec.saves)
	}
}

// A record the cluster would not take is one line, and the wake's own work still
// happened.
func TestARecordThatCannotBeWrittenIsOneLine(t *testing.T) {
	state := &healthState{}
	var buf bytes.Buffer
	h := healthRead{
		Read: func(context.Context) (map[string]update.AppHealth, error) {
			return map[string]update.AppHealth{"radarr": {Ready: false, Reason: "not ready"}}, nil
		},
		State:     state,
		Attention: attention.Recorder{Writer: &healthRecord{err: errors.New("the cluster did not answer")}},
		Out:       &say.Plain{W: &buf},
	}
	h.run(context.Background())
	if !strings.Contains(buf.String(), "the cluster did not answer") {
		t.Fatalf("output = %q, want one line about the record", buf.String())
	}
	if state.saves != 1 {
		t.Errorf("a failed record write stopped the reading being kept (%d saves)", state.saves)
	}
}

// A put-back app's condition lasts as long as the update's hold: a release that
// moves past it, a rollback by hand or a removed hold each clear it, so nothing
// waits forever for a step that will never name the app.
func TestARolledBackConditionLastsAsLongAsTheUpdatesHold(t *testing.T) {
	since := time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name  string
		holds []snapshot.Hold
		open  bool
	}{
		{name: "the update's hold stands", holds: []snapshot.Hold{heldBy("sonarr", snapshot.ByUpdate)}, open: true},
		{name: "a rollback by hand replaced it", holds: []snapshot.Hold{heldBy("sonarr", snapshot.ByRollback)}},
		{name: "the hold lapsed", holds: nil},
		{name: "another app is held", holds: []snapshot.Hold{heldBy("radarr", snapshot.ByUpdate)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := &healthRecord{open: []attention.Notice{{ID: "rolled-back:sonarr", Event: "rolled-back", Text: "sonarr rolled back", Since: since}}}
			h := healthRecordHarness(t, &healthState{}, map[string]update.AppHealth{"sonarr": {Ready: true}}, rec)
			h.ConfigRoot = t.TempDir()
			if c.holds != nil {
				if err := snapshot.SaveHolds(h.ConfigRoot, c.holds); err != nil {
					t.Fatal(err)
				}
			}
			h.run(context.Background())
			if got := len(rec.open) == 1; got != c.open {
				t.Fatalf("the record holds %+v, want open = %v", rec.open, c.open)
			}
		})
	}
}

func heldBy(app, by string) snapshot.Hold {
	image := func(tag string) snapshot.ImageRef {
		return snapshot.ImageRef{Repository: "registry.example.com/seedbox/" + app, Tag: tag}
	}
	return snapshot.Hold{App: app, At: image("4.9.0"), Avoiding: image("5.0.0"), Snapshot: "0.4.0-0.5.0-20260102T030405Z", By: by}
}

func TestAHealthReadNeedsNoCatalog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(req.URL.Path, "/statefulsets"):
			_, _ = io.WriteString(w, `{"kind":"StatefulSetList","apiVersion":"apps/v1","items":[{
				"metadata":{"name":"sonarr","labels":{"app.kubernetes.io/name":"sonarr"}},"spec":{"replicas":1}}]}`)
		case strings.HasSuffix(req.URL.Path, "/pods"):
			_, _ = io.WriteString(w, `{"kind":"PodList","apiVersion":"v1","items":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`)
		}
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	kubeconfig := write("kubeconfig", `apiVersion: v1
kind: Config
clusters: [{name: fake, cluster: {server: "`+srv.URL+`"}}]
users: [{name: fake, user: {}}]
contexts: [{name: fake, context: {cluster: fake, user: fake}}]
current-context: fake
`)
	grant := write("grant.yaml", "namespace: testbox\ngateway:\n  host: box.example.com\nallow: [media]\nstorage:\n  data:\n    path: "+dir+"/data\n  config:\n    path: "+dir+"/config\n")
	values := write("values.yaml", "apps:\n  sonarr:\n    enabled: true\n    run: [sonarr]\n    image:\n      tag: \"4.0\"\n")

	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	o := addUpdateFlags(fs)
	if err := fs.Parse([]string{"--kubeconfig", kubeconfig, "--grant", grant, "--values", values, "--record", filepath.Join(dir, "cluster.yaml")}); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	healthOnly(context.Background(), o, &say.Plain{W: &buf}, hostconf.Config{})

	if strings.Contains(buf.String(), "not checking on the apps") {
		t.Fatalf("the read gave up:\n%s", buf.String())
	}
	state, err := update.FileState{Path: o.statePath()}.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := state.Health["sonarr"]; !ok || got.Ready {
		t.Fatalf("recorded health = %+v, want sonarr not ready", state.Health)
	}
}
