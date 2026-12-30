package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/setup"
	"github.com/swizzin/s5n/internal/update"
)

// rollbackFlags are apply's flags plus rollback's two, a value for testing.
type rollbackFlags struct {
	*applyFlags
	pin   *bool
	plain *bool
}

func addRollbackFlags(fs *flag.FlagSet) *rollbackFlags {
	o := &rollbackFlags{
		applyFlags: addApplyFlags(fs),
		pin:        fs.Bool("pin", false, "pin the old image in your values instead of holding it"),
		plain:      fs.Bool("plain", false, "ask with plain line prompts, not forms"),
	}
	// The chart flag is refused, not ignored, so --help says the installed release
	// is used.
	if f := fs.Lookup("chart-version"); f != nil {
		f.Usage = "not used: a rollback applies the release that is installed"
	}
	return o
}

// options is apply's options and the named app.
func (o *rollbackFlags) options(app string) update.RollbackOptions {
	return update.RollbackOptions{App: app, Apply: o.applyFlags.options(), Pin: *o.pin}
}

// runRollback puts one app back on its old image from its newest snapshot; the
// release is not moved.
func runRollback(ctx context.Context, args []string) {
	// --paths-in-node, as apply takes it, out of --help.
	pathsInNode, args, err := takePathsInNode(args)
	if err != nil {
		fatal(err, 2)
	}
	fs := flag.NewFlagSet("rollback", flag.ExitOnError)
	usageFor(fs, rollbackHelp)
	o := addRollbackFlags(fs)
	if err := fs.Parse(args); err != nil {
		fatal(err, 2)
	}
	o.pathsInNode = pathsInNode
	// Go's parser stops at the app, so parse what follows as flags.
	app := ""
	if rest := fs.Args(); len(rest) > 0 {
		app = rest[0]
		if err := fs.Parse(rest[1:]); err != nil {
			fatal(err, 2)
		}
	}
	if app == "" || fs.NArg() != 0 {
		fatal(errors.New("rollback takes one app: box rollback <app>"), 2)
	}
	if *o.valuesPath == "" {
		fatal(errors.New("no values file: pass --values"), 2)
	}
	// Naming a release cannot be honoured: moving one is `box update`.
	if version := *o.chart.version; version != "" {
		fatal(fmt.Errorf("rollback applies the release that is installed, so --chart-version %s has nothing to do: it puts one app back, not the release", version), 2)
	}

	out := newOutput(terminalSet(*o.plain), *o.yes, startupTheme(*o.valuesPath))
	defer out.Close()
	// The confirm below is the rollback's, not a setup question.
	setPhase(out, "rollback")
	// Reuse bootstrap's cluster, as apply does.
	kc, err := resolveKubeconfig(*o.kubeconfig, bootstrap.RecordPath)
	if err != nil {
		out.Error(err)
		os.Exit(1)
	}
	sb, err := seedbox.Load(*o.grantPath, *o.valuesPath)
	if err != nil {
		out.Error(err)
		os.Exit(1)
	}
	namespace, err := sb.Namespace()
	if err != nil {
		out.Error(err)
		os.Exit(1)
	}
	if err := checkUpdateFinished(ctx, kc, namespace); err != nil {
		out.Error(err)
		os.Exit(1)
	}
	defer sayLeftStopped(ctx, kc, namespace, out)
	finished, err := finishRollbacks(ctx, o.applyFlags, bootstrap.RecordPath, kc, namespace, setup.NetResolver{}, *o.yes, out)
	if err != nil {
		if errors.Is(err, release.ErrCancelled) {
			os.Exit(1)
		}
		out.Error(portRangeHint(err))
		os.Exit(1)
	}
	if slices.ContainsFunc(finished, func(u update.Unfinished) bool { return u.App == app }) {
		return
	}

	// One chart source: the release read from Helm is the one applied back.
	charts := updateChartSource(out)
	applier := &release.Applier{
		Charts: charts,
		// The one question was asked before anything stopped.
		Confirm: answered{},
		Say:     out,
		Open: func(namespace string) (release.ReleaseClient, error) {
			return updateHelm(kc, namespace)
		},
		OpenSecret: func(namespace string) (release.SecretKeys, error) {
			return release.NewSecret(kc, namespace)
		},
		OpenStorage: func(namespace string) (release.StorageClient, error) {
			return release.NewStorage(kc, namespace)
		},
	}
	opts := o.options(app)
	opts.Apply.BoxValues = boxValues(kc)
	opts.Apply.PathsInNode = pathsInNode
	// The apply overlays the hold; one the release moved past is forgotten only
	// after a successful apply.
	holds := newBoxHolds(out)
	opts.Apply.Holds = holds.values
	// A pin is the stronger claim and renders with its digest here too.
	pins := newBoxPins(out, release.Registry{})
	opts.Apply.Pins = pins.values

	rb := &update.Rollback{
		Charts: charts,
		Open: func(namespace string) (update.Release, error) {
			return updateHelm(kc, namespace)
		},
		OpenCluster: func(namespace string) (update.Cluster, error) {
			return update.NewWorkloads(kc, namespace, release.ReleaseName)
		},
		// The newest copy under the grant's config root.
		OpenSnapshots: func(configRoot string, values map[string]any) (update.Snapshots, error) {
			return &update.NewestSnapshots{ConfigRoot: configRoot, Values: values}, nil
		},
		Apply: func(ctx context.Context, opts release.Options) (release.Result, error) {
			return applyThenSettle(ctx, playbackSettler{out, bootstrap.RecordPath}.wrap(applier.Apply), opts, holds, pins)
		},
		Holds:   update.FileHolds{},
		Confirm: confirmer(out, *o.yes),
		Say:     out,
		Floor:   update.InstallFloor,
	}
	if _, err := rb.Run(ctx, opts); err != nil {
		if errors.Is(err, release.ErrCancelled) {
			os.Exit(1)
		}
		out.Error(portRangeHint(err))
		os.Exit(1)
	}
}
