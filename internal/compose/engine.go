package compose

// ─── the engine the Runner starts the jobs on ─────────────────────────────────
//
// From 7.9.0 the RTE of a compose installation is the RTE Runner written in Go: it starts each
// job in a container of its own, through the engine's socket mounted into its container. The
// compose files (the docker repository's, and a Runner's own below) read where that socket is,
// and how the Runner's container may use it, from the .env : RTE_ENGINE, ENGINE_SOCKET,
// ENGINE_SOCKET_GID and RTE_USER.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/ansibleforms/installer/internal/i18n"
	"github.com/ansibleforms/installer/internal/system"
	"github.com/ansibleforms/installer/internal/ui"
)

// socketGID reads the group a socket belongs to ; the tests give their own.
var socketGID = func(path string) (int, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return int(info.Sys().(*syscall.Stat_t).Gid), nil
}

// engineAccess is how a Runner's container reaches the engine that starts its jobs.
type engineAccess struct {
	// Engine is docker or podman.
	Engine string
	// Socket is the engine's socket on this server.
	Socket string
	// GID is the socket's group, which the Runner's user joins.
	GID int
	// User is the Runner's user in its container: 1000, or 0 with rootless Podman, whose
	// container root is the user running Podman.
	User string
}

// findEngine finds the engine's socket on this server: Docker's (DOCKER_HOST when it names a
// unix socket, else /var/run/docker.sock), rootful Podman's (/run/podman/podman.sock) or
// rootless Podman's (/run/user/<uid>/podman/podman.sock), Podman's systemd socket started for
// it first (a server without systemd may run it otherwise: the socket itself decides).
//
// Args:
//
//	ctx: the context, to cancel.
//	r: the runtime.
//
// Returns:
//
//	How the Runner's container reaches it.
//
// Errors:
//
//	When the socket cannot be read.
func findEngine(ctx context.Context, r system.Runtime) (engineAccess, error) {
	a := engineAccess{Engine: string(r), User: "1000"}
	switch {
	case r == system.Podman:
		a.Socket = podmanSocket()
		if geteuid() != 0 {
			a.User = "0"
		}
		_ = system.Run(ctx, "", "systemctl", socketArgs()...)
	default:
		a.Engine, a.Socket = string(system.Docker), "/var/run/docker.sock"
		if v := os.Getenv("DOCKER_HOST"); strings.HasPrefix(v, "unix://") {
			a.Socket = strings.TrimPrefix(v, "unix://")
		}
	}
	gid, err := socketGID(a.Socket)
	if err != nil {
		return a, fmt.Errorf("the %s socket %s cannot be read: %w", a.Engine, a.Socket, err)
	}
	a.GID = gid
	return a, nil
}

// env is what the compose files read of it, for the .env.
//
// Returns:
//
//	RTE_ENGINE, ENGINE_SOCKET, ENGINE_SOCKET_GID and RTE_USER.
func (a engineAccess) env() map[string]string {
	return map[string]string{"RTE_ENGINE": a.Engine, "ENGINE_SOCKET": a.Socket, "ENGINE_SOCKET_GID": strconv.Itoa(a.GID), "RTE_USER": a.User}
}

// prepareEngine readies an installation folder for the Runner: the engine's settings in its
// .env, and the folders every job gets that may not be there yet (made here, so the engine
// does not make them as root): data/python/lib for the libraries the pip install playbook
// adds, data/vars for the vars files and data/uploads for the files uploaded with the forms.
//
// Args:
//
//	ctx: the context, to cancel.
//	r: the runtime.
//	dir: the installation folder.
//
// Errors:
//
//	When the engine cannot be found, or a file cannot be written.
func prepareEngine(ctx context.Context, r system.Runtime, dir string) error {
	a, err := findEngine(ctx, r)
	if err != nil {
		return err
	}
	envPath := filepath.Join(dir, ".env")
	env, err := os.ReadFile(envPath)
	if err != nil {
		return err
	}
	if err := os.WriteFile(envPath, []byte(SetEnv(string(env), a.env())), 0o600); err != nil {
		return err
	}
	// Step: make each folder the jobs get that may be missing
	for _, d := range jobDirs {
		if err := os.MkdirAll(filepath.Join(dir, "data", filepath.FromSlash(d)), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// jobDirs are the folders under data that every job gets (RTE_JOB_MOUNTS) and that the app
// may not have made yet, by their path in the data folder.
var jobDirs = []string{"python/lib", "vars", "uploads"}

// ─── compose on Podman ────────────────────────────────────────────────────────
//
// "podman compose" runs a provider of its own choice: podman-compose, or Docker's compose
// plugin, which reaches Podman through its API socket and fails when that socket is not
// running. readyPodman settles it before compose runs.

var (
	// socketUp tells whether Podman's socket answers ; the tests answer for it.
	socketUp = system.PodmanSocketUp
	// installPodmanCompose installs podman-compose ; the tests install nothing.
	installPodmanCompose = system.InstallPodmanCompose
	// ConfirmInstall asks before podman-compose is installed: no by default, as a runtime is
	// not installed unasked ; cli.Run asks as it does for a runtime (--install-runtime, --yes).
	ConfirmInstall = func(question string) (bool, error) {
		return ui.Confirm(question, i18n.T("app.yes"), i18n.T("app.no"), false)
	}
)

// podmanSocket is Podman's API socket on this server: rootful Podman's, or the user's own.
//
// Returns:
//
//	/run/podman/podman.sock as root, /run/user/<uid>/podman/podman.sock otherwise.
func podmanSocket() string {
	if geteuid() == 0 {
		return "/run/podman/podman.sock"
	}
	return fmt.Sprintf("/run/user/%d/podman/podman.sock", geteuid())
}

// socketArgs are systemctl's arguments that start Podman's socket and enable it at boot.
//
// Returns:
//
//	The system's socket as root, the user's own otherwise (no root needed).
func socketArgs() []string {
	if geteuid() == 0 {
		return []string{"enable", "--now", "podman.socket"}
	}
	return []string{"--user", "enable", "--now", "podman.socket"}
}

// readyPodman makes sure compose works on Podman, in this order: podman-compose when it is
// installed (or the provider the person chose), else Podman's socket when it answers, else
// that socket started, else podman-compose installed as root once agreed.
//
// Args:
//
//	ctx: the context, to cancel.
//	r: the runtime (Docker needs none of it).
//
// Errors:
//
//	When none of it works: the message names both fixes.
func readyPodman(ctx context.Context, r system.Runtime) error {
	if r != system.Podman || system.PreferPodmanCompose() || socketUp(podmanSocket()) {
		return nil
	}
	start := "systemctl " + strings.Join(socketArgs(), " ")
	ui.Step(i18n.T("compose.podmanSocketStarting", "command", start))
	if system.Run(ctx, "", "systemctl", socketArgs()...) == nil && socketUp(podmanSocket()) {
		return nil
	}
	if geteuid() == 0 {
		ok, err := ConfirmInstall(i18n.T("install.confirmRuntime", "runtime", "podman-compose"))
		if err != nil {
			return err
		}
		if ok {
			ui.Step(i18n.T("install.installingRuntime", "runtime", "podman-compose"))
			if err := installPodmanCompose(ctx); err != nil {
				ui.Warn(i18n.T("compose.podmanComposeFailed", "error", err))
			} else if system.PreferPodmanCompose() {
				return nil
			}
		}
	}
	return errors.New(i18n.T("compose.podmanNoCompose", "socket", podmanSocket(), "command", start))
}
