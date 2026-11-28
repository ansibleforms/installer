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
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/ansibleforms/installer/internal/system"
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
	case r == system.Podman && geteuid() == 0:
		a.Socket = "/run/podman/podman.sock"
		_ = system.Run(ctx, "", "systemctl", "enable", "--now", "podman.socket")
	case r == system.Podman:
		a.Socket, a.User = fmt.Sprintf("/run/user/%d/podman/podman.sock", geteuid()), "0"
		_ = system.Run(ctx, "", "systemctl", "--user", "enable", "--now", "podman.socket")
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
// .env, and data/python/lib, the folder every job gets for the libraries the pip install
// playbook adds (made here, so the engine does not make it as root).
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
	return os.MkdirAll(filepath.Join(dir, "data", "python", "lib"), 0o755)
}
