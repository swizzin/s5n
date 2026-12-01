package platform

import (
	"fmt"
	"os"
	"path/filepath"

	"helm.sh/helm/v4/pkg/cli"
)

// helmEnv is a private Helm home for one chart fetch: every path Helm would take from the
// user's environment points inside a 0700 temporary directory box removes when the fetch
// ends.
//
// box runs as root and root's Helm state is the operator's: a stale repository entry
// fails every chart URL with "no cached repo found", a cached chart wins over the pinned
// one, and a getter plugin would run code in box's process. box pulls public artifacts
// only, so an empty home is the whole state (docs/box.md). The settings are a literal
// rather than cli.New(), which reads the environment as it constructs.
type helmEnv struct {
	dir      string
	settings *cli.EnvSettings
}

// newHelmEnv creates the private home; the caller removes it with Close, one fetch
// being one operation.
func newHelmEnv() (*helmEnv, error) {
	dir, err := os.MkdirTemp("", "box-helm-") //nolint:forbidigo // a 0700 directory under a random name: mkdir is atomic, nothing can be planted
	if err != nil {
		return nil, fmt.Errorf("private helm directory: %w", err)
	}
	return &helmEnv{
		dir: dir,
		settings: &cli.EnvSettings{
			RepositoryConfig: filepath.Join(dir, "repositories.yaml"),
			RepositoryCache:  filepath.Join(dir, "repository"),
			ContentCache:     filepath.Join(dir, "content"),
			RegistryConfig:   filepath.Join(dir, "registry", "config.json"),
			PluginsDirectory: filepath.Join(dir, "plugins"),
		},
	}, nil
}

// Close removes the home. A failed removal is not a failed install: reporting a leaked
// temp directory instead of the chart installed would be the wrong answer.
func (e *helmEnv) Close() error { return os.RemoveAll(e.dir) } //nolint:forbidigo // the 0700 directory this fetch made under a random name
