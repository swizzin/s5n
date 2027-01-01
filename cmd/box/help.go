package main

// help.go is every command's --help. A page says what the command does, how to call it, its
// arguments, its flags in groups, examples and where the documentation is. A flag's own text
// is where the flag is defined, with its default in it; a page only places the flag in a
// group, and flagArgs names the value it takes. TestHelp runs every command's -h and fails on
// a registered flag no page places, so a new flag cannot reach a release unlisted.

import (
	"flag"
	"io"
	"os"
	"strings"

	"github.com/swizzin/s5n/internal/migrate/bundle"
)

const docsSite = "https://s5n.swizzin.ltd"

// valuesUsage is --values on every command: the default is the person's own file, so it is
// written the way they would type it rather than the path this process resolved.
const valuesUsage = "your values file (default: ~/.config/box/values.yaml)"

// helpRow is two columns: an example and what it does, or an argument and what it is.
type helpRow struct{ left, right string }

type helpGroup struct {
	title string
	flags []string
}

type helpPage struct {
	summary  string
	usage    []string
	args     []helpRow
	groups   []helpGroup
	hidden   []string // registered, refused if passed, and listed nowhere
	examples []helpRow
	docs     string // a path on docsSite
}

// helpWidth is the line length help wraps at.
const helpWidth = 80

// usageFor makes a flag set print page. A requested -h goes to stdout, so it pages through
// less; a bad flag's usage goes to stderr with the error.
func usageFor(fs *flag.FlagSet, page helpPage) {
	fs.Usage = func() {
		w := fs.Output()
		if askedForHelp(os.Args[1:]) {
			w = os.Stdout
		}
		page.write(w, fs)
	}
}

func askedForHelp(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if isHelpFlag(a) {
			return true
		}
	}
	return false
}

// isHelpFlag is the spellings of -h that Go's flag package answers.
func isHelpFlag(a string) bool {
	return a == "-h" || a == "-help" || a == "--help"
}

// isHelpCommand is a help request in a command's place: `box help`, `box --help`.
func isHelpCommand(a string) bool {
	return a == "help" || isHelpFlag(a)
}

func isSwitch(f *flag.Flag) bool {
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

func (p helpPage) write(w io.Writer, fs *flag.FlagSet) {
	var b strings.Builder
	b.WriteString(strings.Join(wrap(p.summary, helpWidth), "\n") + "\n\nUsage:\n")
	for _, u := range p.usage {
		b.WriteString("  " + u + "\n")
	}
	if len(p.args) > 0 {
		b.WriteString("\nArguments:\n")
		writeRows(&b, p.args)
	}
	placed := map[string]bool{}
	for _, name := range p.hidden {
		placed[name] = true
	}
	for _, g := range p.groups {
		rows := make([]helpRow, 0, len(g.flags))
		for _, name := range g.flags {
			placed[name] = true
			f := fs.Lookup(name)
			if f == nil {
				rows = append(rows, helpRow{"--" + name, "(not a flag of this command)"}) // TestHelp fails on this
				continue
			}
			left := "--" + name
			if arg := flagArgs[name]; arg != "" && !isSwitch(f) {
				left += " " + arg
			}
			rows = append(rows, helpRow{left, f.Usage})
		}
		if len(rows) > 0 {
			b.WriteString("\n" + g.title + ":\n")
			writeRows(&b, rows)
		}
	}
	var unplaced []helpRow
	fs.VisitAll(func(f *flag.Flag) {
		if !placed[f.Name] {
			unplaced = append(unplaced, helpRow{"--" + f.Name, f.Usage})
		}
	})
	if len(unplaced) > 0 {
		b.WriteString("\nUnlisted:\n")
		writeRows(&b, unplaced)
	}
	if len(p.examples) > 0 {
		b.WriteString("\nExamples:\n")
		for i, e := range p.examples {
			if i > 0 {
				b.WriteString("\n")
			}
			b.WriteString("  # " + e.right + "\n")
			b.WriteString("  " + e.left + "\n")
		}
	}
	if p.docs != "" {
		b.WriteString("\nDocs: " + docsSite + p.docs + "\n")
	}
	_, _ = io.WriteString(w, b.String())
}

// writeRows prints each row the way a man page does: the flag or argument on its own line,
// its text indented under it and wrapped.
func writeRows(b *strings.Builder, rows []helpRow) {
	const indent = "        "
	for _, r := range rows {
		b.WriteString("  " + r.left + "\n")
		for _, l := range wrap(r.right, helpWidth-len(indent)) {
			b.WriteString(indent + l + "\n")
		}
	}
}

func wrap(s string, width int) []string {
	var lines []string
	line := ""
	for _, word := range strings.Fields(s) {
		if line != "" && len(line)+1+len(word) > width {
			lines = append(lines, line)
			line = word
			continue
		}
		if line != "" {
			line += " "
		}
		line += word
	}
	return append(lines, line)
}

func join(lists ...[]string) []string {
	var out []string
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}

const unattendedInstall = "sudo box bootstrap --yes --domain box.example.com \\\n" +
	"    --data-path /srv/s5n/data --config-path /srv/s5n/config \\\n" +
	"    --apps qbittorrent,sonarr,radarr,prowlarr,plex,tautulli,seerr"

// The help tables. Flag names repeat across pages because the commands share flags.
//
//nolint:goconst // help text is data: a flag's name on two pages is the same flag, and a constant per name would only rename it.
var (
	// flagArgs is the value each flag takes, as its help shows it. A flag with none is a switch.
	flagArgs = map[string]string{
		"source":             "<platform>",
		"apps":               "<list>",
		"box-namespace":      "<namespace>",
		"chart-repo":         "<ref>",
		"chart-version":      "<version>",
		"config-path":        "<dir>",
		"data-path":          "<dir>",
		"domain":             "<name>",
		"from-dir":           "<dir>",
		"gateway-class":      "<name>",
		"instance":           "<name>",
		"grant":              "<file>",
		"kubeconfig":         "<file>",
		"lines":              "<number>",
		"login":              "<name>",
		"mount":              "<name=dir>",
		"namespace":          "<namespace>",
		"out":                "<file>",
		"password-file":      "<file>",
		"pgid":               "<gid>",
		"puid":               "<uid>",
		"qbittorrent-preset": "<preset>",
		"record":             "<file>",
		"root":               "<dir>",
		"set-transient":      "<key=value>",
		"values":             "<file>",
	}

	// The shared groups: where a box's files are and which release it runs. Every command that
	// takes them lists them last, under Advanced.
	answerFlags  = []string{"domain", "data-path", "config-path", "apps", "qbittorrent-preset", "login", "password-file", "set-transient"}
	ownerFlags   = []string{"namespace", "puid", "pgid"}
	fileFlags    = []string{"values", "grant", "record", "kubeconfig"}
	releaseFlags = []string{"chart-version", "chart-repo"}

	bootstrapHelp = helpPage{
		summary: "Install a cluster if the host has none, install the platform, then run configure.",
		usage:   []string{"sudo box bootstrap [flags]"},
		groups: []helpGroup{
			{"Answers", answerFlags},
			{"Options", []string{"yes", "dry-run", "plain"}},
			{"Advanced", join(ownerFlags, []string{"gateway-class"}, fileFlags, releaseFlags)},
		},
		examples: []helpRow{
			{"sudo box bootstrap", "set up a box, asking each question"},
			{"sudo box bootstrap --dry-run", "show what bootstrap would decide, and change nothing"},
			{unattendedInstall, "set up a box without asking"},
		},
		docs: "/start/install/",
	}

	enableIPv6Help = helpPage{
		summary: "Enable IPv6 for a box that was installed without it. Every app will restart.",
		usage:   []string{"sudo box enable-ipv6 [flags]"},
		groups: []helpGroup{
			{"Options", []string{"yes", "plain"}},
			{"Advanced", join([]string{"values", "grant", "record"}, releaseFlags)},
		},
		examples: []helpRow{
			{"sudo box enable-ipv6", "show this server's IPv6 address, ask, and enable IPv6"},
		},
		docs: "/start/requirements/",
	}

	chpasswdHelp = helpPage{
		summary: "Change the login's password, or the app password with --apps.",
		usage:   []string{"sudo box chpasswd [flags]"},
		groups: []helpGroup{
			{"Options", []string{"apps", "password-file", "sign-out", "yes", "plain"}},
			{"Advanced", []string{"grant", "record", "kubeconfig"}},
		},
		examples: []helpRow{
			{"sudo box chpasswd", "change the login"},
			{"sudo box chpasswd --sign-out", "change it and sign out all browsers"},
			{"sudo box chpasswd --apps", "change the app password"},
		},
		docs: "/guides/passwords/",
	}

	configureHelp = helpPage{
		summary: "Ask the seedbox's questions, write the grant and values file, then apply. Current answers are filled in.",
		usage:   []string{"sudo box configure [flags]"},
		groups: []helpGroup{
			{"Answers", join(answerFlags, []string{"mount"})},
			{"Options", []string{"yes", "plain"}},
			{"Advanced", join(ownerFlags, []string{"values", "grant", "kubeconfig"}, releaseFlags)},
		},
		examples: []helpRow{
			{"sudo box configure", "answer the questions again"},
			{`sudo box configure --apps \
    qbittorrent,sonarr,radarr,prowlarr,plex,tautulli,seerr,bazarr`, "change the apps"},
		},
		docs: "/guides/configure/",
	}

	applyHelp = helpPage{
		summary: "Apply the grant and values file to the seedbox, on the release it runs.",
		usage:   []string{"box apply [flags]"},
		groups: []helpGroup{
			{"Options", []string{"yes", "trust-network-policy"}},
			{"Advanced", join(fileFlags, releaseFlags)},
		},
		examples: []helpRow{
			{"box apply", "show the changes, ask, and apply them"},
			{"sudo box apply --trust-network-policy", "install on a cluster box could not prove enforces NetworkPolicy"},
		},
		docs: "/guides/configure/",
	}

	updateHelp = helpPage{
		summary: "Move box, k0s, the platform layer and the seedbox to the newest release.",
		usage:   []string{"box update [flags]"},
		groups: []helpGroup{
			{"Options", []string{"check", "retry", "yes", "hold-box", "rollback-box", "plain"}},
			{"Advanced", join([]string{"timer"}, fileFlags, releaseFlags)},
		},
		examples: []helpRow{
			{"box update --check", "show what an update would do"},
			{"box update --retry", "take the release a failed update left held, and ask first"},
			{"box update", "update the platform and the seedbox, asking first"},
			{"sudo box update --rollback-box", "put the previous box back"},
		},
		docs: "/guides/updates/",
	}

	statusHelp = helpPage{
		summary: "Print what this box is: its apps, its wiring, its storage, the last update, the next check, and anything held.",
		usage:   []string{"box status [flags]"},
		groups:  []helpGroup{{"Advanced", fileFlags}},
		examples: []helpRow{
			{"box status", "print the box's state"},
			{"box status; echo $?", "read the answer too: 0 healthy, 1 a problem listed, 2 nothing could be read"},
		},
		docs: "/guides/updates/#status",
	}

	logsHelp = helpPage{
		summary: "Print an app's log, newest lines last.",
		usage:   []string{"box logs <app> [flags]"},
		args:    []helpRow{{"<app>", "the app, as box status lists it, e.g. sonarr or sonarr-4k"}},
		groups: []helpGroup{
			{"Options", []string{"lines", "follow", "previous"}},
			{"Advanced", fileFlags},
		},
		hidden: []string{"f"},
		examples: []helpRow{
			{"box logs sonarr", "print Sonarr's last 100 lines"},
			{"box logs sonarr -f", "follow it until Ctrl-C or the app stops"},
			{"box logs sonarr --previous", "print the run before its last restart"},
		},
		docs: "/guides/updates/#logs",
	}

	rollbackHelp = helpPage{
		summary: "Put an app back on the image it ran before the last update.",
		usage:   []string{"box rollback <app> [flags]"},
		args:    []helpRow{{"<app>", "the app, by its catalog name, e.g. sonarr or sonarr-4k"}},
		groups: []helpGroup{
			{"Options", []string{"pin", "yes", "plain"}},
			{"Advanced", []string{"values", "grant", "kubeconfig", "chart-repo"}},
		},
		hidden: []string{"chart-version"},
		examples: []helpRow{
			{"box rollback radarr", "put Radarr back, held until a release ships a new image"},
			{"box rollback radarr --pin", "put Radarr back, pinned in your values"},
		},
		docs: "/guides/updates/#rollbacks",
	}

	pinHelp = helpPage{
		summary: "Pin an app to a version, tag or digest in your values file, then apply.",
		usage:   []string{"box pin <app> <ref> [flags]"},
		args: []helpRow{
			{"<app>", "the app, by its catalog name, e.g. qbittorrent or sonarr-4k"},
			{"<ref>", "a version (5.3), a tag (5.3-lt2.1), a digest (sha256:...) or tag@digest; a version or tag follows its tag's rebuilds, a digest is frozen"},
		},
		groups: []helpGroup{
			{"Options", []string{"yes", "plain"}},
			{"Advanced", []string{"values", "grant", "record", "kubeconfig", "chart-repo"}},
		},
		hidden: []string{"chart-version"},
		examples: []helpRow{
			{"box pin qbittorrent 5.3", "stay on qBittorrent 5.3, taking its patch releases and rebuilds"},
			{"box pin qbittorrent 5.3.1", "stay on qBittorrent 5.3.1, taking its rebuilds"},
			{"box pin radarr sha256:<digest>", "freeze Radarr at one image"},
		},
		docs: "/guides/updates/#pin-an-app",
	}

	unpinHelp = helpPage{
		summary: "Remove an app's pin from your values file, then apply. The app follows the release again.",
		usage:   []string{"box unpin <app> [flags]"},
		args:    []helpRow{{"<app>", "the app, by its catalog name, e.g. qbittorrent or sonarr-4k"}},
		groups: []helpGroup{
			{"Options", []string{"yes", "plain"}},
			{"Advanced", []string{"values", "grant", "record", "kubeconfig", "chart-repo"}},
		},
		hidden: []string{"chart-version"},
		examples: []helpRow{
			{"box unpin qbittorrent", "move qBittorrent back to the release's image"},
		},
		docs: "/guides/updates/#pin-an-app",
	}

	presetHelp = helpPage{
		summary: "Set qBittorrent to a preset, replacing the values it has.",
		usage: []string{
			"box preset qbittorrent <preset> [flags]",
			"box preset qbittorrent --undo [flags]",
		},
		args: []helpRow{
			{"<preset>", "light, 1g or 10g+; it writes qBittorrent.conf and the values file's apps.qbittorrent.preset"},
		},
		groups: []helpGroup{
			{"Options", []string{"undo", "plain"}},
			{"Advanced", []string{"values", "grant", "kubeconfig", "chart-repo"}},
		},
		examples: []helpRow{
			{"sudo box preset qbittorrent 10g+", "stop qBittorrent, write the 10g+ settings, and start it"},
			{"sudo box preset qbittorrent --undo", "put the settings the newest backup holds back"},
		},
		docs: "/apps/qbittorrent/#presets",
	}

	shellHelp = helpPage{
		summary: "Run a command in a throwaway toolbox pod on the box, or open a shell in one.",
		usage: []string{
			"sudo box shell [flags]",
			"sudo box shell [flags] -- <cmd> [args...]",
		},
		args: []helpRow{
			{"<cmd> [args...]", "the command to run; without one, box opens a shell"},
		},
		groups: []helpGroup{
			{"Advanced", []string{"grant", "kubeconfig", "chart-repo"}},
		},
		examples: []helpRow{
			{"sudo box shell", "open a shell on /data, running as the seedbox's own user"},
			{"sudo box shell -- mkbrr version", "run one command, and exit with the code it answered"},
			{"sudo box shell -- ncdu /data/downloads", "look at what a directory of downloads takes"},
		},
		docs: "/reference/data-layout/",
	}

	installHelp = helpPage{
		summary: "Turn an allowed app, or one of its instances, on in your values, then apply.",
		usage:   []string{"box install <app> [flags]"},
		args:    []helpRow{{"<app>", "the app, by its catalog name, e.g. sonarr"}},
		groups: []helpGroup{
			{"Options", []string{"instance", "yes", "plain"}},
			{"Advanced", join([]string{"values", "grant", "kubeconfig"}, releaseFlags)},
		},
		examples: []helpRow{
			{"box install sonarr", "turn Sonarr on"},
			{"box install sonarr --instance 4k", "turn on the second instance root allowed"},
		},
		docs: "/guides/configure/",
	}

	removeHelp = helpPage{
		summary: "Turn an app, or one of its instances, off in your values, then apply. Its config is kept unless --purge.",
		usage:   []string{"box remove <app> [flags]"},
		args:    []helpRow{{"<app>", "the app, by its catalog name, e.g. sonarr"}},
		groups: []helpGroup{
			{"Options", []string{"instance", "purge", "yes", "plain"}},
			{"Advanced", join([]string{"values", "grant", "kubeconfig"}, releaseFlags)},
		},
		examples: []helpRow{
			{"box remove sonarr", "turn Sonarr off and keep its settings"},
			{"box remove sonarr --purge", "turn it off and delete its settings"},
		},
		docs: "/guides/configure/",
	}

	allowHelp = helpPage{
		summary: "Let this box run an app or a catalog group, assigning its node ports, then apply.",
		usage:   []string{"sudo box allow <app|group> [flags]"},
		args:    []helpRow{{"<app|group>", "an app, or a catalog group such as torrent or media"}},
		groups: []helpGroup{
			{"Options", []string{"instance", "yes", "plain"}},
			{"Advanced", join([]string{"values", "grant", "kubeconfig"}, releaseFlags)},
		},
		examples: []helpRow{
			{"sudo box allow plex", "let this box run Plex"},
			{"sudo box allow sonarr --instance 4k", "add a second Sonarr instance to the grant"},
			{"sudo box allow media", "allow every app in the media group"},
		},
		docs: "/guides/configure/",
	}

	disallowHelp = helpPage{
		summary: "Take an app or a catalog group back, turning it off, then apply; --purge deletes the config.",
		usage:   []string{"sudo box disallow <app|group> [flags]"},
		args:    []helpRow{{"<app|group>", "an app, or a catalog group such as torrent or media"}},
		groups: []helpGroup{
			{"Options", []string{"purge", "yes", "plain"}},
			{"Advanced", join([]string{"values", "grant", "kubeconfig"}, releaseFlags)},
		},
		examples: []helpRow{
			{"sudo box disallow plex", "stop this box running Plex and free its port"},
			{"sudo box disallow plex --purge", "do that, and delete Plex's settings"},
		},
		docs: "/guides/configure/",
	}

	migrateDiscoverHelp = helpPage{
		summary: "Read a seedbox box did not install and write a snapshot of the plan. Changes nothing.",
		usage:   []string{"sudo box migrate discover [flags]"},
		groups: []helpGroup{
			{"Options", []string{"out", "data-path", "source", "namespace", "from-dir", "rehearsal", "minimal", "plain"}},
			{"Advanced", []string{"kubeconfig", "root", "chart-version", "chart-repo"}},
		},
		examples: []helpRow{
			{"sudo box migrate discover", "read the cluster and plan the move"},
			{"sudo box migrate discover --data-path /srv/library", "name the data root of a source that runs no download client"},
			{"sudo box migrate discover --from-dir ./manifests", "plan from saved manifests"},
			{"sudo box migrate discover --source swizzin", "plan a move from a classic swizzin host"},
			{"sudo box migrate discover --rehearsal", "plan a rehearsal on a throwaway host"},
		},
		hidden: []string{"plex-minimal"},
		docs:   "/guides/migrate/",
	}

	migrateCutoverHelp = helpPage{
		summary: "Take the final snapshot once the source's apps are stopped, then set up the box.",
		usage:   []string{"sudo box migrate cutover [flags]"},
		groups: []helpGroup{
			{"Answers", []string{"domain", "login", "password-file", "config-path", "box-namespace"}},
			{"Options", []string{"replace-cluster", "export", "out", "data-path", "source", "namespace", "from-dir", "minimal", "details", "yes", "plain", "no-prior-discover"}},
			{"Advanced", join([]string{"yolo", "root"}, fileFlags, releaseFlags)},
		},
		examples: []helpRow{
			{"sudo box migrate cutover", "print the stop commands; run again once the apps are stopped"},
			{"sudo box migrate cutover --replace-cluster", "snapshot, then print how to remove this cluster"},
		},
		hidden: []string{"plex-minimal"},
		docs:   "/guides/migrate/",
	}

	migrateApplyHelp = helpPage{
		summary: "Set up a box from a snapshot, or adopt the snapshot into this one.",
		usage:   []string{"sudo box migrate apply [<snapshot>] [flags]"},
		args:    []helpRow{{"<snapshot>", "the snapshot file or unpacked directory to apply (default: the newest in " + bundle.Dir + "/)"}},
		groups: []helpGroup{
			{"Answers", []string{"domain", "login", "password-file", "config-path", "box-namespace"}},
			{"Options", []string{"details", "yes", "plain", "trust-network-policy", "rollback"}},
			{"Advanced", join([]string{"yolo"}, fileFlags, releaseFlags)},
		},
		examples: []helpRow{
			{"sudo box migrate apply", "set up from the newest snapshot"},
			{"sudo box migrate apply ./migrate-final.tar.gz", "set up from a snapshot carried from another host"},
			{"sudo box migrate apply ./migrate-final/", "set up from an unpacked snapshot whose plan you edited"},
			{"sudo box migrate apply --rollback ./migrate-final.tar.gz", "roll back the home moves before the new apps start"},
		},
		docs: "/guides/migrate/",
	}
)

// topUsage is `box`, `box help` and `box --help`.
const topUsage = `Manage an s5n seedbox.

Usage:
  box <command> [flags]

Setup:
  bootstrap   install a cluster if the host has none, then set up the seedbox
  configure   answer the setup questions again, then apply

Day to day:
  apply       apply the changes in your values file
  update      move box and the seedbox to the newest release
  status      print what this box is: apps, wiring, storage, updates
  logs        print an app's log, newest lines last
  rollback    put an app back on the image it ran before the last update
  pin         pin an app to a version, tag or digest
  unpin       let a pinned app follow the release again
  preset      set qBittorrent to a preset, replacing the values it has
  shell       run a command in a throwaway toolbox pod, or open a shell
  install     turn an allowed app or instance on, then apply
  remove      turn an app or instance off, then apply

Root only:
  allow       let this box run an app or a group, assigning its ports
  disallow    take an app or a group back, turning it off
  chpasswd    change the login or the app password
  enable-ipv6 enable IPv6 for a box installed without it

Moving in:
  migrate     migrate a seedbox from Kubernetes or swizzin to s5n

Other:
  help        print help for a command: box help <command>
  version     print box's version

Docs: ` + docsSite + "\n"

// migrateUsage is `box migrate` and a bad migrate command.
const migrateUsage = `Migrate a seedbox from Kubernetes or swizzin to s5n.

Usage:
  box migrate <command> [flags]

Commands:
  discover   read the source and write a plan; changes nothing
  cutover    take the final snapshot once apps are stopped, then set up the box
  apply      set up a box from a snapshot

A move:
  sudo box migrate discover    # make the plan
  sudo box migrate cutover     # stop the apps it names, then run it again

Docs: ` + docsSite + "/guides/migrate/\n"
