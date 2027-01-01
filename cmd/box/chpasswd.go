package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"k8s.io/client-go/kubernetes"

	"github.com/swizzin/s5n/internal/authelia"
	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/kube"
	"github.com/swizzin/s5n/internal/login"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/setup"
)

const (
	chpasswdCmd     = "chpasswd"
	chpasswdCommand = "sudo box " + chpasswdCmd
	loginRowName    = "login"
	restartWait     = 5 * time.Minute
)

type chpasswdFlags struct {
	apps, signOut, yes, plain               *bool
	passwordFile, grant, kubeconfig, record *string
}

func addChpasswdFlags(fs *flag.FlagSet) chpasswdFlags {
	return chpasswdFlags{
		apps:         fs.Bool("apps", false, "change the app password"),
		signOut:      fs.Bool("sign-out", false, "also sign out all browsers"),
		passwordFile: fs.String("password-file", "", "read the new password from a file, or stdin with - (default: ask, or generate one)"),
		yes:          fs.Bool("yes", false, "do not ask"),
		plain:        fs.Bool("plain", false, "ask with plain line prompts, not forms"),
		grant:        fs.String("grant", seedbox.GrantPath("root"), "the grant file (default: "+seedbox.GrantPath("root")+")"),
		kubeconfig:   fs.String("kubeconfig", "", "use this kubeconfig and no other"),
		record:       fs.String("record", bootstrap.RecordPath, "the cluster record (default: "+bootstrap.RecordPath+")"),
	}
}

func runChpasswd(ctx context.Context, args []string) {
	fs := flag.NewFlagSet(chpasswdCmd, flag.ExitOnError)
	usageFor(fs, chpasswdHelp)
	o := addChpasswdFlags(fs)
	if err := parseNoArgs(fs, chpasswdCmd, args); err != nil {
		fatal(err, 2)
	}
	if os.Geteuid() != 0 {
		fatal(say.Subject{Facts: []string{"only root can change a password"}, Command: chpasswdCommand}, 1)
	}
	if *o.apps && *o.signOut {
		fatal(errors.New("--sign-out doesn't work with --apps"), 2)
	}
	out := newOutput(terminalSet(*o.plain), *o.yes, startupTheme(""))
	run := o.login
	if *o.apps {
		run = o.appPasswords
	}
	if err := run(ctx, out); err != nil {
		if !errors.Is(err, release.ErrCancelled) && !errors.Is(err, setup.ErrCancelled) {
			out.Error(err)
		}
		out.Close()
		os.Exit(1)
	}
	out.Close()
}

func (o chpasswdFlags) ask(out say.Reporter, name string, valid func(string) error) (string, bool, error) {
	password, made, err := setup.NewPassword{
		Name:       name,
		File:       *o.passwordFile,
		Unattended: *o.yes,
		Valid:      valid,
		Prompt:     newPrompt(out, terminalSet(*o.plain), startupTheme("")),
		Say:        out,
	}.Get()
	redact(password)
	return password, made, err
}

func (o chpasswdFlags) login(ctx context.Context, out say.Reporter) error {
	sb, err := seedbox.Load(*o.grant, "")
	if err != nil {
		return err
	}
	name, err := sb.Login()
	if err != nil {
		return err
	}
	change := loginChange{host: login.LinuxHost{}, dir: authelia.HostPath, name: name, out: out}
	if *o.signOut {
		kubeconfig, err := resolveKubeconfig(*o.kubeconfig, *o.record)
		if err != nil {
			return err
		}
		cs, err := kube.Clientset(kubeconfig)
		if err != nil {
			return err
		}
		change.signOut = func(ctx context.Context) error {
			return restartWorkload(ctx, cs, authelia.SystemNamespace, workloadTarget{kind: kindDeployment, name: authelia.ServiceName}, 2*time.Second)
		}
	}
	password, made, err := o.ask(out, "new password", setup.ValidatePassword)
	if err != nil {
		return err
	}
	return change.run(ctx, password, made)
}

type loginChange struct {
	host      login.Host
	dir, name string
	signOut   func(ctx context.Context) error
	out       say.Reporter
}

func (c loginChange) run(ctx context.Context, password string, made bool) error {
	if err := login.SetPassword(c.host, c.dir, c.name, password); err != nil {
		if errors.Is(err, login.ErrNoRow) {
			return say.Subject{Facts: []string{err.Error()}, Command: "sudo box " + configureCmd}
		}
		return err
	}
	c.out.Rows([]say.Row{{Mark: say.MarkDone, Name: loginRowName, Facts: []string{"password changed"}}})
	if made {
		redact(password)
		c.out.Line("password: " + password + "  (shown once)")
	}
	if c.signOut == nil {
		return nil
	}
	const label = "signing out all browsers"
	step := c.out.Start(say.Op{Name: loginRowName, Label: label, Plain: label, Budget: restartWait})
	if err := c.signOut(ctx); err != nil {
		step.Failed(err)
		return say.Subject{Facts: []string{"password changed, browsers not signed out: " + err.Error()}, Command: chpasswdCommand + " --sign-out"}
	}
	step.Done("all browsers signed out")
	return nil
}

func restartWorkload(ctx context.Context, cs kubernetes.Interface, namespace string, target workloadTarget, poll time.Duration) error {
	old, _, err := deletePodsForTargets(ctx, cs, namespace, map[workloadTarget]bool{target: true})
	if err != nil || len(old) == 0 {
		return err
	}
	waited, _, err := waitForReplacements(ctx, cs, namespace, old, restartWait, poll, nil)
	if err != nil {
		return err
	}
	if !waited.Done {
		return fmt.Errorf("%s not ready after %s", target.name, restartWait)
	}
	return nil
}
