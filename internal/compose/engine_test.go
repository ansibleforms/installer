package compose

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ansibleforms/installer/internal/system"
)

// TestFindEngine checks the engine's socket and how the Runner's container uses it: Docker's,
// or DOCKER_HOST's ; rootful Podman's, its systemd socket started ; rootless Podman's, run as
// the container's root ; and a socket that cannot be read.
func TestFindEngine(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	t.Setenv("DOCKER_HOST", "")
	if a, err := findEngine(ctx, system.Docker); err != nil || a != (engineAccess{"docker", "/var/run/docker.sock", 998, "1000"}) {
		t.Errorf("docker: %+v %v", a, err)
	}
	t.Setenv("DOCKER_HOST", "unix:///run/user/1001/docker.sock")
	if a, _ := findEngine(ctx, system.Docker); a.Socket != "/run/user/1001/docker.sock" {
		t.Errorf("DOCKER_HOST: %+v", a)
	}
	geteuid = func() int { return 0 }
	if a, err := findEngine(ctx, system.Podman); err != nil || a != (engineAccess{"podman", "/run/podman/podman.sock", 998, "1000"}) || !h.bin.Called("systemctl enable --now podman.socket") {
		t.Errorf("rootful podman: %+v %v", a, err)
	}
	geteuid = func() int { return 1001 }
	if a, err := findEngine(ctx, system.Podman); err != nil || a != (engineAccess{"podman", "/run/user/1001/podman/podman.sock", 998, "0"}) || !h.bin.Called("systemctl --user enable --now podman.socket") {
		t.Errorf("rootless podman: %+v %v", a, err)
	}
	socketGID = func(string) (int, error) { return 0, errors.New("no such file") }
	if _, err := findEngine(ctx, system.Podman); err == nil || !strings.Contains(err.Error(), "podman socket /run/user/1001/podman/podman.sock cannot be read") {
		t.Errorf("no socket: %v", err)
	}
	if err := prepareEngine(ctx, system.Podman, t.TempDir()); err == nil {
		t.Error("prepared without a socket")
	}
}

// TestSocketGID checks a file's group is read.
func TestSocketGID(t *testing.T) {
	f := filepath.Join(t.TempDir(), "sock")
	_ = os.WriteFile(f, nil, 0o600)
	if gid, err := socketGID(f); err != nil || gid != os.Getgid() {
		t.Errorf("gid %d %v", gid, err)
	}
	if _, err := socketGID(f + ".missing"); err == nil {
		t.Error("a missing file")
	}
}

// TestPrepareEngine checks the .env gets the engine's settings and data/python/lib is made, and
// that a folder without a .env, or whose .env cannot be written, stops it.
func TestPrepareEngine(t *testing.T) {
	newHost(t)
	ctx := context.Background()
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, ".env"), []byte("RTE_TOKEN=x\nRTE_USER=1000\n"), 0o600)
	if err := prepareEngine(ctx, system.Docker, dir); err != nil {
		t.Fatal(err)
	}
	env, _ := os.ReadFile(filepath.Join(dir, ".env"))
	for _, want := range []string{"RTE_ENGINE=docker", "ENGINE_SOCKET=/var/run/docker.sock", "ENGINE_SOCKET_GID=998", "RTE_USER=1000", "RTE_TOKEN=x"} {
		if !strings.Contains(string(env), want) {
			t.Errorf(".env lacks %s: %s", want, env)
		}
	}
	if info, err := os.Stat(filepath.Join(dir, "data", "python", "lib")); err != nil || !info.IsDir() {
		t.Error("no data/python/lib")
	}
	if err := prepareEngine(ctx, system.Docker, t.TempDir()); err == nil {
		t.Error("no .env")
	}
	ro := t.TempDir()
	_ = os.WriteFile(filepath.Join(ro, ".env"), nil, 0o400)
	_ = os.Chmod(ro, 0o500)
	defer os.Chmod(ro, 0o700)
	if err := prepareEngine(ctx, system.Docker, ro); err == nil && os.Geteuid() != 0 {
		t.Error("a .env that cannot be written")
	}
}
