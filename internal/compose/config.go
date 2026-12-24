package compose

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ansibleforms/installer/internal/i18n"
	"github.com/ansibleforms/installer/internal/releases"
	"github.com/ansibleforms/installer/internal/system"
	"github.com/ansibleforms/installer/internal/ui"
)

// ─── the roles, categories and constants, for a rollback ──────────────────────
//
// From 7.11.0 AnsibleForms moves the roles, the categories and the constants out of
// data/config.yaml into data/roles, data/categories and data/constants, on its first start. An
// older version reads config.yaml only: put back after that, it would have no roles and no forms.
// So an upgrade that crosses 7.11.0 saves config.yaml first, on Compose, native and Kubernetes
// alike, and its rollback writes it back and moves the new folders aside: left in place, they
// would keep the next upgrade from moving the keys again.

// configMoved is the first version with the roles, categories and constants out of config.yaml.
var configMoved = releases.Version{Major: 7, Minor: 11}

// The scripts of a data folder, run by sh in it. The config file is their first argument ; when
// it is empty, CONFIG_PATH of the container they run in, else config.yaml.
const (
	configFile = `f="${1:-${CONFIG_PATH:-config.yaml}}"; `
	// the folders that are there already
	listConfigScript = `for d in roles categories constants; do [ ! -e "$d" ] || echo "$d"; done`
	saveConfigScript = configFile + `[ ! -f "$f" ] || cat "$f"`
	// $2 : the size of the config file on the standard input ("" : there is none) ; $3 : what a folder moved aside
	// is called after its name ; then the folders. A config file that is read only (a ConfigMap)
	// is left: the new version could not change it either. It is written from a copy beside it, once
	// that one is whole: a standard input that ends early leaves it as it is, never empty. Prints
	// what it moved, by its new name.
	restoreConfigScript = configFile + `saved="$2"; suffix="$3"; shift 3
if [ -n "$saved" ] && { [ ! -e "$f" ] || [ -w "$f" ]; }; then
  (umask 077; cat > "$f.restore") && [ "$(wc -c < "$f.restore")" -eq "$saved" ] || { rm -f "$f.restore"; echo "$f could not be written" >&2; exit 1; }
  cat "$f.restore" > "$f" || exit 1
  rm -f "$f.restore"
fi
for d in "$@"; do
  [ -e "$d" ] || continue
  mv "$d" "$d.$suffix" || exit 1
  echo "$d.$suffix"
done`
)

// DataShell is how a script runs in an installation's data folder: on this server, through a
// container, or in the app's pod.
//
// Args:
//
//	script: the script, for sh -c.
//	args: its arguments ($1...).
//
// Returns:
//
//	The folder to run it from ("" for the current one), the program and its arguments.
type DataShell func(script string, args ...string) (string, string, []string)

// SavedConfig is what a rollback to a version before 7.11.0 needs: a copy of config.yaml, and
// which of the three folders the upgrade made.
type SavedConfig struct {
	// File is the copy ("" : there was no config file, the database holds the config).
	File string
	// Path is the config file, as the scripts take it ("" : the container's own).
	Path string
	// Made are the folders that were not there before the upgrade.
	Made []string
	// Version is the version upgraded to.
	Version string
}

// SaveConfig saves the config file before an upgrade that crosses 7.11.0. Run before the new
// version's files are added: they may bring the folders too.
//
// Args:
//
//	ctx: the context, to cancel.
//	sh: runs a script in the data folder.
//	from: the version installed.
//	to: the version upgraded to.
//	path: the config file, from the data folder ("" : the container's own).
//	dest: where the copy goes.
//
// Returns:
//
//	What Restore needs, nil when the upgrade does not cross 7.11.0.
//
// Errors:
//
//	When the data folder cannot be read or the copy cannot be written.
func SaveConfig(ctx context.Context, sh DataShell, from, to, path, dest string) (*SavedConfig, error) {
	f, ferr := releases.ParseVersion(from)
	t, terr := releases.ParseVersion(to)
	if ferr != nil || terr != nil || f.Compare(configMoved) >= 0 || t.Compare(configMoved) < 0 {
		return nil, nil
	}
	dir, name, args := sh(listConfigScript)
	out, err := system.Output(ctx, dir, name, args...)
	if err != nil {
		return nil, errors.New(i18n.T("compose.configFailed", "error", err))
	}
	c := &SavedConfig{File: dest, Path: path, Version: to}
	there := strings.Fields(out)
	for _, d := range []string{"roles", "categories", "constants"} {
		if !slices.Contains(there, d) {
			c.Made = append(c.Made, d)
		}
	}
	dir, name, args = sh(saveConfigScript, path)
	if err := system.ToFile(ctx, dir, dest, name, args...); err != nil {
		return nil, errors.New(i18n.T("compose.configFailed", "error", err))
	}
	if info, err := os.Stat(dest); err == nil && info.Size() == 0 {
		_ = os.Remove(dest)
		c.File = ""
	}
	return c, nil
}

// Restore puts the config file back and moves the folders the upgrade made aside. It never fails
// the rollback: what went wrong is said in a warning, with what to do by hand.
//
// Args:
//
//	ctx: the context, to cancel.
//	sh: runs a script in the data folder.
func (c *SavedConfig) Restore(ctx context.Context, sh DataShell) {
	if c == nil {
		return
	}
	ui.Step(i18n.T("compose.configRestoring"))
	content, saved := "", ""
	var err error
	if c.File != "" {
		var data []byte
		data, err = os.ReadFile(c.File)
		content, saved = string(data), strconv.Itoa(len(data))
		// SaveConfig keeps no empty copy : one that is now would empty the config file
		if err == nil && len(data) == 0 {
			err = errors.New(c.File + ": empty")
		}
	}
	var out string
	if err == nil {
		suffix := c.Version + "." + time.Now().Format("20060102-150405")
		dir, name, args := sh(restoreConfigScript, append([]string{c.Path, saved, suffix}, c.Made...)...)
		out, err = system.Input(ctx, dir, content, name, args...)
	}
	if err != nil {
		file := c.File
		if file == "" {
			file = "config.yaml"
		}
		ui.Warn(i18n.T("compose.configNotRestored", "error", err, "file", file))
		return
	}
	if moved := strings.Fields(out); len(moved) > 0 {
		ui.Muted(i18n.T("compose.configAside", "version", c.Version, "folders", strings.Join(moved, ", ")))
	}
}

// dataShell runs a script in a Compose installation's data folder with the rights its files need,
// which belong to the containers' user: directly as root or as that user (uid 1000), through
// podman unshare rootless, through a short container for a docker group member (as own does).
//
// Args:
//
//	r: the runtime.
//	data: the data folder.
//
// Returns:
//
//	The shell.
func dataShell(r system.Runtime, data string) DataShell {
	return func(script string, args ...string) (string, string, []string) {
		run := append([]string{"sh", "-c", script, "sh"}, args...)
		switch {
		case geteuid() == 0 || geteuid() == 1000 && r != system.Podman:
			return data, run[0], run[1:]
		case r == system.Podman:
			return data, "podman", append([]string{"unshare"}, run...)
		}
		return "", "docker", append([]string{"run", "--rm", "-i", "-v", data + ":/d", "-w", "/d", "busybox"}, run...)
	}
}

// configPath is where the app reads its config file, from the data folder: CONFIG_PATH of the
// .env, a path of the container, when it is in the data folder's mount, else config.yaml.
//
// Args:
//
//	env: the installation's .env.
//
// Returns:
//
//	The file's path, from the data folder.
func configPath(env string) string {
	if rel, ok := strings.CutPrefix(envValue(env, "CONFIG_PATH"), "/app/dist/persistent/"); ok {
		return rel
	}
	return "config.yaml"
}
