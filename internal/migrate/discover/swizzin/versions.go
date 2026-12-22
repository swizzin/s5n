package swizzin

import (
	"debug/buildinfo"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/swizzin/s5n/internal/homeguard"
)

const (
	maxVersionText   = 4 << 20
	maxVersionBinary = 64 << 20
	dpkgStatus       = "/var/lib/dpkg/status"
	homePrefix       = "~/"
)

type versionFile struct {
	path string
	read func(*os.File) string
}

type versionSource struct {
	packages []string
	files    []versionFile
}

//nolint:goconst // the keys are swizzin's lock names.
var versionSources = map[string]versionSource{
	"qbittorrent":  {packages: []string{"qbittorrent-nox"}},
	"transmission": {packages: []string{"transmission-daemon"}},
	"rtorrent":     {packages: []string{"rtorrent"}},
	"deluge":       {packages: []string{"deluged", "deluge-common"}},
	"plex":         {packages: []string{"plexmediaserver"}},
	"jellyfin":     {packages: []string{"jellyfin-server"}},
	"emby":         {packages: []string{"emby-server"}},
	"syncthing":    {packages: []string{"syncthing"}},
	"jfago":        {packages: []string{"jfa-go"}},
	"sonarr":       {files: []versionFile{{"/opt/Sonarr/Sonarr.dll", dotnetVersion}, {"/opt/Sonarr/Sonarr.exe", dotnetVersion}}},
	"radarr":       {files: []versionFile{{"/opt/Radarr/Radarr.dll", dotnetVersion}}},
	"prowlarr":     {files: []versionFile{{"/opt/Prowlarr/Prowlarr.dll", dotnetVersion}}},
	"lidarr":       {files: []versionFile{{"/opt/Lidarr/Lidarr.dll", dotnetVersion}}},
	"jackett":      {files: []versionFile{{"~/Jackett/jackett.dll", dotnetVersion}}},
	"qui":          {files: []versionFile{{"/usr/bin/qui", goVersion}}},
	"netronome":    {files: []versionFile{{"/usr/bin/netronome", goVersion}}},
	"navidrome":    {files: []versionFile{{"/opt/navidrome/navidrome", goVersion}}},
	"nzbhydra":     {files: []versionFile{{"/opt/nzbhydra2/changelog.md", textVersion(`(?m)^#+ v?([0-9][0-9.]+)`)}}},
	"nzbget":       {files: []versionFile{{"~/nzbget/ChangeLog.md", nzbgetVersion}, {"~/nzbget/ChangeLog", nzbgetVersion}}},
	"sabnzbd":      {files: []versionFile{{"/opt/sabnzbd/sabnzbd/version.py", textVersion(`(?m)^__version__ = "([0-9][0-9.]+)`)}}},
	"bazarr":       {files: []versionFile{{"/opt/bazarr/VERSION", textVersion(`^v?([0-9][0-9.]+)`)}}},
	"tautulli":     {files: []versionFile{{"/opt/tautulli/plexpy/version.py", tautulliVersion}}},
	"calibreweb":   {files: []versionFile{{"/opt/calibreweb/cps/constants.py", textVersion(`(?m)^STABLE_VERSION\s*=.*?'([0-9][0-9.]+)`)}}},
	"flood":        {files: []versionFile{{"/usr/lib/node_modules/flood/package.json", npmVersion}, {"/usr/local/lib/node_modules/flood/package.json", npmVersion}}},
}

var nzbgetVersion = textVersion(`(?m)^nzbget-v?([0-9][0-9.]+)`)

func (r *Reader) installedVersion(lock string, owner homeguard.User, packages map[string]string) string {
	source := versionSources[lock]
	for _, name := range source.packages {
		if v := plainVersion(packages[name]); v != "" {
			return v
		}
	}
	for _, f := range source.files {
		at := f.path
		if rest, ok := strings.CutPrefix(at, homePrefix); ok {
			at = path.Join(owner.Home, rest)
		}
		file, err := r.openRegular(at)
		if err != nil {
			continue
		}
		v := plainVersion(f.read(file))
		file.Close() //nolint:errcheck // read only
		if v != "" {
			return v
		}
	}
	return ""
}

func (r *Reader) openRegular(logical string) (*os.File, error) {
	info, err := r.lstat(logical)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New(logical + " is not a file")
	}
	rel, err := r.resolve(path.Clean(logical))
	if err != nil {
		return nil, err
	}
	root, err := r.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(rel)
}

func (r *Reader) installedPackages() map[string]string {
	data, _, err := r.readFile(dpkgStatus)
	if err != nil {
		return nil
	}
	return parsePackages(string(data))
}

func parsePackages(status string) map[string]string {
	out := map[string]string{}
	for _, block := range strings.Split(status, "\n\n") {
		var name, version string
		installed := false
		for _, line := range strings.Split(block, "\n") {
			key, value, _ := strings.Cut(line, ": ")
			switch key {
			case "Package":
				name = value
			case "Version":
				version = value
			case "Status":
				installed = strings.HasSuffix(value, " installed")
			}
		}
		if installed && name != "" {
			out[name] = version
		}
	}
	return out
}

var leadingVersion = regexp.MustCompile(`^(?:[0-9]+:)?v?([0-9]+(?:\.[0-9]+)+)`)

func plainVersion(raw string) string {
	m := leadingVersion.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return ""
	}
	return m[1]
}

func textVersion(pattern string) func(*os.File) string {
	re := regexp.MustCompile(pattern)
	return func(f *os.File) string {
		m := re.FindSubmatch(readUpTo(f, maxVersionText))
		if m == nil {
			return ""
		}
		return string(m[1])
	}
}

var tautulliParts = regexp.MustCompile(`(?m)^(?:MAJOR|MINOR|PATCH)_VERSION = ([0-9]+)`)

func tautulliVersion(f *os.File) string {
	data := readUpTo(f, maxVersionText)
	if parts := tautulliParts.FindAllSubmatch(data, -1); len(parts) == 3 {
		return string(parts[0][1]) + "." + string(parts[1][1]) + "." + string(parts[2][1])
	}
	m := regexp.MustCompile(`(?m)^PLEXPY_RELEASE_VERSION = "v?([0-9][0-9.]+)`).FindSubmatch(data)
	if m == nil {
		return ""
	}
	return string(m[1])
}

func npmVersion(f *os.File) string {
	var pkg struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(readUpTo(f, maxVersionText), &pkg) != nil {
		return ""
	}
	return pkg.Version
}

// goVersion ignores a version with a dash: v0.17.1-0.20261122091131-d306583e2222 is a
// build after 0.17.0, not 0.17.1 (https://go.dev/ref/mod#pseudo-versions).
func goVersion(f *os.File) string {
	info, err := buildinfo.Read(f)
	if err != nil || strings.Contains(info.Main.Version, "-") {
		return ""
	}
	return info.Main.Version
}

// dotnetVersion reads VS_FIXEDFILEINFO, the version Windows shows for the file
// (https://learn.microsoft.com/windows/win32/api/verrsrc/ns-verrsrc-vs_fixedfileinfo).
// The .deps.json beside it says 1.0.0 for Radarr, Prowlarr and Lidarr.
func dotnetVersion(f *os.File) string {
	const header = "\xbd\x04\xef\xfe\x00\x00\x01\x00"
	data := readUpTo(f, maxVersionBinary)
	at := strings.Index(string(data), header)
	if at < 0 || at+16 > len(data) {
		return ""
	}
	high := binary.LittleEndian.Uint32(data[at+8:])
	low := binary.LittleEndian.Uint32(data[at+12:])
	return fmt.Sprintf("%d.%d.%d.%d", high>>16, high&0xffff, low>>16, low&0xffff)
}

func readUpTo(f *os.File, limit int64) []byte {
	data, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return nil
	}
	return data
}
