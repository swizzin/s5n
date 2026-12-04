package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/qbtpreset"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/update"
)

const (
	// presetCommand is the command's one spelling.
	presetCommand = "preset"
)

// presetFlags are `box preset`'s flags. There is no --yes: every run stops qBittorrent,
// and the confirm is the answer to that.
type presetFlags struct {
	undo       *bool
	plain      *bool
	grantPath  *string
	valuesPath *string
	kubeconfig *string
	repo       *string
}

func addPresetFlags(fs *flag.FlagSet) *presetFlags {
	valuesDefault := ""
	if home, err := os.UserHomeDir(); err == nil {
		valuesDefault = seedbox.ValuesPath(home)
	}
	return &presetFlags{
		undo:       fs.Bool("undo", false, "put back the settings the newest backup holds"),
		plain:      fs.Bool("plain", false, "ask with plain line prompts, not forms"),
		grantPath:  fs.String("grant", seedbox.GrantPath("root"), "the grant file (default: "+seedbox.GrantPath("root")+")"),
		valuesPath: fs.String("values", valuesDefault, valuesUsage),
		kubeconfig: fs.String("kubeconfig", "", "use this kubeconfig and no other"),
		repo:       fs.String("chart-repo", release.DefaultChartRepo, "the chart's OCI repository (default: "+release.DefaultChartRepo+")"),
	}
}

// presetArgs parses the app and the preset; Go's parser stops at the first argument, so
// what follows is parsed again as flags.
func presetArgs(fs *flag.FlagSet, args []string) (app, name string, err error) {
	if err := fs.Parse(args); err != nil {
		return "", "", err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		return "", "", errors.New("box preset takes the app: box preset qbittorrent <preset>")
	}
	app = rest[0]
	if err := fs.Parse(rest[1:]); err != nil {
		return "", "", err
	}
	rest = fs.Args()
	if len(rest) == 0 {
		return app, "", nil
	}
	name = rest[0]
	if err := fs.Parse(rest[1:]); err != nil {
		return "", "", err
	}
	if fs.NArg() != 0 {
		return "", "", fmt.Errorf("box preset takes one preset: %q is not one", strings.Join(fs.Args(), " "))
	}
	return app, name, nil
}

// runPreset replaces qBittorrent's tuning with a preset, or puts the newest backup back.
func runPreset(ctx context.Context, args []string) {
	fs := flag.NewFlagSet(presetCommand, flag.ExitOnError)
	usageFor(fs, presetHelp)
	o := addPresetFlags(fs)
	app, name, err := presetArgs(fs, args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "box: %v\n", err)
		os.Exit(2)
	}
	if app != qbtpreset.App {
		fmt.Fprintf(os.Stderr, "box: preset tunes %s, not %q\n", qbtpreset.App, app)
		os.Exit(2)
	}
	switch {
	case *o.undo && name != "":
		fmt.Fprintf(os.Stderr, "box: --undo puts the newest backup back and takes no preset, so %q has nothing to do\n", name)
		os.Exit(2)
	case !*o.undo && name == "":
		fmt.Fprintln(os.Stderr, "box: preset takes one tuning: box preset qbittorrent <light|1g|10g+>")
		os.Exit(2)
	}
	// The command stops qBittorrent and asks first: on a pipe the question waits for a key
	// nobody can press, so nothing is read before this answer.
	if !isTerminal(os.Stdin) {
		fmt.Fprintln(os.Stderr, "box: preset asks before it stops qBittorrent, so run it from a terminal")
		os.Exit(2)
	}
	if *o.valuesPath == "" {
		fmt.Fprintln(os.Stderr, "box: no values file: pass --values")
		os.Exit(2)
	}

	out := newOutput(terminalSet(*o.plain), false, startupTheme(*o.valuesPath))
	defer out.Close()
	if err := hostFiles(out, bootstrap.RecordPath, *o.grantPath); err != nil {
		out.Error(err)
		os.Exit(1)
	}
	kc, err := release.ResolveKubeconfig(*o.kubeconfig, os.Getenv("KUBECONFIG"), bootstrap.FilesystemRecords{Path: bootstrap.RecordPath})
	if err != nil {
		out.Error(err)
		os.Exit(1)
	}

	p := &qbtpreset.Preset{
		Files:  &qbtpreset.Local{},
		Charts: chartSource(out),
		Open: func(namespace string) (qbtpreset.Release, error) {
			return updateHelm(kc, namespace)
		},
		OpenCluster: func(namespace string) (qbtpreset.Cluster, error) {
			w, err := update.NewWorkloads(kc, namespace, release.ReleaseName)
			if err != nil {
				return nil, err
			}
			return presetCluster{w: w}, nil
		},
		Confirm: confirmer(out, false),
		Say:     out,
	}
	if _, err := p.Run(ctx, qbtpreset.Options{
		App:        app,
		Preset:     name,
		Undo:       *o.undo,
		GrantPath:  *o.grantPath,
		ValuesPath: *o.valuesPath,
		ChartRepo:  *o.repo,
	}); err != nil {
		if errors.Is(err, release.ErrCancelled) {
			os.Exit(1)
		}
		out.Error(portRangeHint(err))
		os.Exit(1)
	}
}

// presetCluster is qbtpreset.Cluster over the release's StatefulSets.
type presetCluster struct{ w *update.Workloads }

func (c presetCluster) Workload(ctx context.Context, app string) (qbtpreset.AppWorkload, error) {
	got, err := c.w.Workload(ctx, app)
	if err != nil {
		return qbtpreset.AppWorkload{}, err
	}
	return qbtpreset.AppWorkload{Replicas: got.Replicas, ImageTag: got.Image.Tag}, nil
}

func (c presetCluster) DryRunScale(ctx context.Context, app string, replicas int32) error {
	return c.w.DryRunScale(ctx, app, replicas)
}

func (c presetCluster) Pods(ctx context.Context, app string) ([]string, error) {
	return c.w.AppPods(ctx, app)
}

func (c presetCluster) Scale(ctx context.Context, app string, replicas int32) error {
	return c.w.Scale(ctx, app, replicas)
}

func (c presetCluster) Gone(ctx context.Context, app string) (bool, error) {
	return c.w.Gone(ctx, app)
}
