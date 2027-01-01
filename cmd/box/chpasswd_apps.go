package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/chpasswd"
	"github.com/swizzin/s5n/internal/kube"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/setup"
	"github.com/swizzin/s5n/internal/update"
)

const chpasswdAppsCommand = chpasswdCommand + " --apps"

func (o chpasswdFlags) appPasswords(ctx context.Context, out say.Reporter) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sb, err := seedbox.Load(*o.grant, "")
	if err != nil {
		return err
	}
	namespace, err := sb.Namespace()
	if err != nil {
		return err
	}
	root, err := update.ConfigRoot(sb)
	if err != nil {
		return err
	}
	uid, _ := sb.Owner()
	kubeconfig, err := resolveKubeconfig(*o.kubeconfig, *o.record)
	if err != nil {
		return err
	}
	if err := checkUpdateFinished(ctx, kubeconfig, namespace); err != nil {
		return err
	}
	helm, err := newHelm(kubeconfig, namespace)
	if err != nil {
		return err
	}
	values, exists, err := helm.Deployed(ctx)
	if err != nil {
		return err
	}
	if !exists {
		return say.Subject{Facts: []string{"no apps installed"}, Command: "sudo box " + configureCmd}
	}
	if own, _ := values["secrets"].(map[string]any); own["existingSecret"] != nil && own["existingSecret"] != "" {
		return errors.New("your passwords are in secrets.existingSecret. Change them there")
	}
	secret, err := release.NewSecret(kubeconfig, namespace)
	if err != nil {
		return err
	}
	cs, err := kube.Clientset(kubeconfig)
	if err != nil {
		return err
	}
	login, _ := values["login"].(string)
	on, off := release.AppAccounts(values)
	pods := playbackProxyDoer(kubeconfig, namespace)
	pods.forwardAll = true
	change := appsChange{
		box: chpasswd.Box{
			Secret:   secret,
			Accounts: on,
			Off:      off,
			Login:    login,
			URL:      func(app string) string { return "http://" + net.JoinHostPort(app, strconv.Itoa(appPort(values, app))) },
			HTTP:     pods,
			Restart: func(ctx context.Context, app string) error {
				return restartWorkload(ctx, cs, namespace, workloadTarget{kind: kindStatefulSet, name: app}, 2*time.Second)
			},
			Config:    root,
			UID:       uid,
			Say:       out,
			VerifyFor: time.Minute,
			Poll:      2 * time.Second,
		},
		confirm: confirmer(out, *o.yes),
		ask: func() (string, bool, error) {
			return o.ask(out, "new app password", func(password string) error {
				return errors.Join(setup.ValidatePassword(password), chpasswd.ValidPassword(password))
			})
		},
		out: out,
	}
	return change.run(ctx)
}

func appPort(values map[string]any, app string) int {
	all, _ := values["apps"].(map[string]any)
	entry, _ := all[app].(map[string]any)
	switch port := entry["port"].(type) {
	case int:
		return port
	case int64:
		return int(port)
	case float64:
		return int(port)
	}
	return 0
}

type appsChange struct {
	box     chpasswd.Box
	confirm asker
	ask     func() (password string, made bool, err error)
	out     say.Reporter
}

func (c appsChange) run(ctx context.Context) error {
	if len(c.box.Accounts) == 0 {
		c.out.Rows([]say.Row{{Mark: say.MarkDone, Name: "app password", Facts: []string{"not used by any installed app"}}})
		return nil
	}
	password, made, err := c.ask()
	if err != nil {
		return err
	}
	var names, restarts []string
	for _, a := range c.box.Accounts {
		names = append(names, a.Name)
		if chpasswd.Restarts(a.App) {
			restarts = append(restarts, a.Name)
		}
	}
	c.out.Line("This will replace the password in " + say.And(names) + ".")
	c.out.Line("Your devices will need the new one.")
	if len(restarts) > 0 {
		c.out.Line(say.And(restarts) + " will restart.")
	}
	ok, err := c.confirm.Ask("change the app password?", false)
	if err != nil {
		return err
	}
	if !ok {
		c.out.Line("oh heck, nvm")
		return release.ErrCancelled
	}
	redact(password)
	results, err := c.box.Set(ctx, password)
	c.report(results, password, made)
	c.sayBehind(ctx, password)
	if err != nil {
		return say.Subject{Facts: []string{"app password change interrupted: " + err.Error()}, Command: chpasswdAppsCommand}
	}
	if failed := slices.DeleteFunc(results, func(r chpasswd.Result) bool { return r.Err == nil }); len(failed) > 0 {
		names := make([]string, len(failed))
		for i, r := range failed {
			names[i] = r.Name
		}
		return say.Subject{Facts: []string{"password unchanged in " + say.And(names)}, Command: chpasswdAppsCommand}
	}
	return nil
}

func (c appsChange) sayBehind(ctx context.Context, password string) {
	behind, err := c.box.Behind(ctx, password)
	if err != nil {
		c.out.Warn(fmt.Sprintf("couldn't check apps that are off: %v", err))
		return
	}
	for _, a := range behind {
		c.out.Rows([]say.Row{{Mark: say.MarkNeeds, Name: a.App, State: stateOff, Facts: []string{"password unchanged"}}})
	}
}

func (c appsChange) report(results []chpasswd.Result, password string, made bool) {
	var changed release.Result
	var rows []say.Row
	for _, r := range results {
		if r.Changed {
			changed.Passwords = append(changed.Passwords, release.AppPassword{
				App: r.App, Name: r.Name, Login: r.Login, Password: password, Shared: true, Known: !made,
			})
		}
		if r.Kept != "" {
			rows = append(rows, say.Row{Mark: say.MarkNeeds, Name: r.App, Facts: []string{r.Kept, "change it in " + r.Name}})
		}
		if len(r.Others) > 0 {
			rows = append(rows, say.Row{Mark: say.MarkNeeds, Name: r.App, Facts: []string{
				"password unchanged for " + strings.Join(r.Others, " and "), "change it in " + r.Name}})
		}
	}
	if len(rows) > 0 {
		c.out.Rows(rows)
	}
	showAppPasswords(c.out, changed)
}
