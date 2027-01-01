package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/hostguard"
	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
)

const (
	enableIPv6Cmd     = "enable-ipv6"
	ipv6RowName       = "IPv6"
	enableIPv6Command = "sudo box " + enableIPv6Cmd
)

var errIPv6Undone = errors.New("box could not enable IPv6 and remains IPv4 only")

type enableIPv6Flags struct {
	record, grantPath, valuesPath *string
	yes, plain                    *bool
}

func addEnableIPv6Flags(fs *flag.FlagSet) enableIPv6Flags {
	addChartFlags(fs, chartVersionBootstraps)
	valuesDefault := ""
	if home, err := os.UserHomeDir(); err == nil {
		valuesDefault = seedbox.ValuesPath(home)
	}
	return enableIPv6Flags{
		record:     fs.String("record", bootstrap.RecordPath, "the cluster record (default: "+bootstrap.RecordPath+")"),
		grantPath:  fs.String("grant", seedbox.GrantPath("root"), "the grant file (default: "+seedbox.GrantPath("root")+")"),
		valuesPath: fs.String("values", valuesDefault, valuesUsage),
		yes:        fs.Bool("yes", false, "do not ask"),
		plain:      fs.Bool("plain", false, "ask with plain line prompts, not forms"),
	}
}

func bootstrapArgs(fs *flag.FlagSet, kubeconfig string) []string {
	var args []string
	fs.Visit(func(f *flag.Flag) { args = append(args, "--"+f.Name+"="+f.Value.String()) })
	return append(args, "--kubeconfig="+kubeconfig, "--yes")
}

func runEnableIPv6(ctx context.Context, args []string) {
	fs := flag.NewFlagSet(enableIPv6Cmd, flag.ExitOnError)
	usageFor(fs, enableIPv6Help)
	o := addEnableIPv6Flags(fs)
	if err := parseNoArgs(fs, enableIPv6Cmd, args); err != nil {
		fatal(err, 2)
	}
	if os.Geteuid() != 0 {
		fatal(say.Subject{Facts: []string{"only root can enable IPv6"}, Command: enableIPv6Command}, 1)
	}
	out := newOutput(terminalSet(*o.plain), *o.yes, startupTheme(*o.valuesPath))
	fail := func(err error) {
		if !errors.Is(err, release.ErrCancelled) {
			out.Error(err)
		}
		out.Close()
		os.Exit(1)
	}
	kubeconfig, err := managedKubeconfig(*o.record)
	if err != nil {
		fail(err)
	}
	cluster, err := platform.NewCluster(kubeconfig)
	if err != nil {
		fail(err)
	}
	sb, err := seedbox.Load(*o.grantPath, *o.valuesPath)
	if err != nil {
		fail(err)
	}
	run := ipv6Run{
		engine: bootstrap.K0sIPv6{
			Hop:      bootstrap.K0sHop{Say: out, ConfPath: kubeconfig},
			Cluster:  cluster,
			Guard:    ipv6Guard{host: hostGuard{record: *o.record, planOnly: hostGuardPlanOnly}},
			Firewall: bootstrap.Firewalld{},
			Marker:   bootstrap.IPv6SetupPath(*o.record),
		},
		uplink:    bootstrap.LinuxNet{}.Uplink,
		confirm:   confirmer(out, *o.yes),
		bootstrap: func(ctx context.Context) { runBootstrap(ctx, bootstrapArgs(fs, kubeconfig)) },
		domain:    grantDomain(sb),
		out:       out,
	}
	if err := run.run(ctx); err != nil {
		fail(err)
	}
	out.Close()
}

func managedKubeconfig(record string) (string, error) {
	rec, err := bootstrap.FilesystemRecords{Path: record}.Load()
	switch {
	case err != nil:
		return "", err
	case rec == nil:
		return "", errors.New("no box detected")
	case rec.Source != bootstrap.SourceK0sManaged:
		return "", errors.New("box didn't install this cluster, so it can't enable IPv6")
	}
	return rec.Kubeconfig, nil
}

type ipv6Run struct {
	engine    bootstrap.K0sIPv6
	uplink    func() (bootstrap.Uplink, error)
	confirm   asker
	bootstrap func(ctx context.Context)
	domain    string
	out       say.Reporter
}

func (r ipv6Run) run(ctx context.Context) error {
	state, err := r.engine.Look()
	if err != nil {
		return err
	}
	if state.Converted && bootstrap.ReadIPv6Setup(r.engine.Marker) == bootstrap.IPv6SetupNone {
		r.out.Rows([]say.Row{{Mark: say.MarkDone, Name: ipv6RowName, Facts: []string{"already enabled"}}})
		return nil
	}
	up, err := r.uplink()
	if err != nil {
		return err
	}
	if up.Address6 == "" {
		return errors.New("no public IPv6 detected")
	}
	r.engine.Address6 = up.Address6

	r.out.Line("This server's IPv6 address is " + up.Address6 + ".")
	r.out.Line("Every app will restart. Your box will be down for a few minutes.")
	ok, err := r.confirm.Ask("enable IPv6?", false)
	if err != nil {
		return err
	}
	if !ok {
		r.out.Line("oh heck, nvm")
		return release.ErrCancelled
	}

	const label = "enabling IPv6"
	step := r.out.Start(say.Op{Name: ipv6RowName, Label: label, Plain: label})
	finish, err := r.engine.Enable(ctx)
	if err != nil {
		step.Failed(err)
		if errors.Is(err, bootstrap.ErrIPv6Undone) {
			r.out.Detail(err.Error())
			return errIPv6Undone
		}
		return say.Subject{Facts: []string{"IPv6 enablement encountered an error: " + err.Error()}, Command: enableIPv6Command}
	}
	step.Done("enabled in the cluster")

	r.bootstrap(ctx)
	if err := finish(); err != nil {
		return err
	}
	r.out.Line(fmt.Sprintf("IPv6 is now enabled. Add an AAAA record for %s with %s to enable web traffic over IPv6", r.domain, up.Address6))
	return nil
}

type ipv6Guard struct {
	host  hostGuard
	write func(context.Context, hostguard.Spec) error
}

func (g ipv6Guard) Open(ctx context.Context, networks []string) error {
	return g.set(ctx, func(spec *hostguard.Spec) (err error) {
		spec.V6 = networks
		spec.Trusted, err = trustedUIDs(true)
		return err
	})
}

func (g ipv6Guard) Close(ctx context.Context) error {
	return g.set(ctx, func(spec *hostguard.Spec) error {
		spec.V6 = nil
		if uids, err := trustedUIDs(true); err == nil {
			spec.Trusted = uids
		}
		return nil
	})
}

func (g ipv6Guard) set(ctx context.Context, edit func(*hostguard.Spec) error) error {
	path := hostguard.Path(g.host.record)
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) || g.host.planOnly {
		return nil
	}
	if err != nil {
		return err
	}
	spec, err := hostguard.Parse(path, raw)
	if err != nil {
		return err
	}
	if err := edit(&spec); err != nil {
		return err
	}
	if g.write != nil {
		return g.write(ctx, spec)
	}
	return g.host.Write(ctx, spec)
}

func statusIPv6Rows(f statusFacts) []say.Row {
	switch f.IPv6 {
	case bootstrap.IPv6SetupInterrupted:
		return []say.Row{{Mark: say.MarkNeeds, Name: ipv6RowName, Facts: []string{"setup interrupted"}, Command: enableIPv6Command}}
	case bootstrap.IPv6SetupRunning:
		return []say.Row{{Mark: say.MarkNote, Name: ipv6RowName, Facts: []string{"enabling"}}}
	}
	return nil
}
