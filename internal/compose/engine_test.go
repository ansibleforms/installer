package compose

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ansibleforms/installer/internal/state"
	"github.com/ansibleforms/installer/internal/system"
	"github.com/ansibleforms/installer/internal/ui"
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

// TestPrepareEngine checks the .env gets the engine's settings and the jobs' folders are made
// (data/python/lib, data/vars, data/uploads), and that a folder without a .env, whose .env
// cannot be written, or whose data folder cannot take them, stops it.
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
	for _, d := range []string{"python/lib", "vars", "uploads"} {
		if info, err := os.Stat(filepath.Join(dir, "data", d)); err != nil || !info.IsDir() {
			t.Errorf("no data/%s", d)
		}
	}
	blocked := t.TempDir()
	_ = os.WriteFile(filepath.Join(blocked, ".env"), nil, 0o600)
	_ = os.WriteFile(filepath.Join(blocked, "data"), nil, 0o644)
	if err := prepareEngine(ctx, system.Docker, blocked); err == nil {
		t.Error("a data folder that is a file")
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

// TestReadyPodman checks compose on Podman settled in order: nothing for Docker ; the
// provider the person chose kept ; podman-compose used when installed ; the socket when it
// answers ; the socket started as the user (and as root) ; podman-compose installed as root
// once agreed ; and every way it still fails, with a message that names both fixes.
func TestReadyPodman(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	up := false
	socketUp = func(path string) bool { return up && strings.HasSuffix(path, "/podman/podman.sock") }
	// systemctl starts the socket unless FAIL names it
	h.bin.Add(t, "systemctl", fakeProgram("systemctl", ""))

	if err := readyPodman(ctx, system.Docker); err != nil {
		t.Errorf("docker: %v", err)
	}
	t.Setenv("PODMAN_COMPOSE_PROVIDER", "docker-compose")
	if err := readyPodman(ctx, system.Podman); err != nil || os.Getenv("PODMAN_COMPOSE_PROVIDER") != "docker-compose" || h.bin.Called("systemctl") {
		t.Errorf("the person's provider: %v", err)
	}
	t.Setenv("PODMAN_COMPOSE_PROVIDER", "")
	h.bin.Add(t, "podman-compose", "")
	if err := readyPodman(ctx, system.Podman); err != nil || os.Getenv("PODMAN_COMPOSE_PROVIDER") != "podman-compose" {
		t.Errorf("podman-compose: %v", err)
	}
	if name, args := composeCmd(system.Podman, "af", "ps"); name != "podman" || strings.Join(args, " ") != "compose -p af ps" {
		t.Errorf("command %s %q", name, args)
	}
	_ = os.Remove(filepath.Join(h.bin.Dir, "podman-compose"))
	t.Setenv("PODMAN_COMPOSE_PROVIDER", "")

	up = true
	if err := readyPodman(ctx, system.Podman); err != nil || h.bin.Called("systemctl") {
		t.Errorf("socket up: %v", err)
	}
	// down : started as the user, then up
	up = false
	hookOn(t, "systemctl --user enable --now podman.socket", "echo > \"$FAKEBIN_LOG.up\"")
	socketUp = func(string) bool { _, err := os.Stat(h.bin.Dir + "/.calls.up"); return err == nil }
	if err := readyPodman(ctx, system.Podman); err != nil || !h.bin.Called("systemctl --user enable --now podman.socket") {
		t.Errorf("socket started: %v", err)
	}
	socketUp = func(string) bool { return false }

	// as a user, nothing else to try
	t.Setenv("FAIL", "podman.socket")
	err := readyPodman(ctx, system.Podman)
	if err == nil || !strings.Contains(err.Error(), "install podman-compose") || !strings.Contains(err.Error(), "systemctl --user enable --now podman.socket") || !strings.Contains(err.Error(), "/run/user/1001/podman/podman.sock") {
		t.Errorf("a user: %v", err)
	}

	// as root : the system's socket, then podman-compose once agreed
	geteuid = func() int { return 0 }
	asked := ""
	ConfirmInstall = func(q string) (bool, error) { asked = q; return false, nil }
	if err := readyPodman(ctx, system.Podman); err == nil || !strings.Contains(err.Error(), "systemctl enable --now podman.socket") || !strings.Contains(asked, "podman-compose") {
		t.Errorf("declined: %v, asked %q", err, asked)
	}
	ConfirmInstall = func(string) (bool, error) { return false, errors.New("cancelled") }
	if err := readyPodman(ctx, system.Podman); err == nil || err.Error() != "cancelled" {
		t.Errorf("cancelled: %v", err)
	}
	ConfirmInstall = func(string) (bool, error) { return true, nil }
	installPodmanCompose = func(context.Context) error { return errors.New("no package") }
	if err := readyPodman(ctx, system.Podman); err == nil || !strings.Contains(err.Error(), "podman-compose") {
		t.Errorf("not installed: %v", err)
	}
	// installed, but not on the PATH
	installPodmanCompose = func(context.Context) error { return nil }
	if err := readyPodman(ctx, system.Podman); err == nil {
		t.Error("installed but not found")
	}
	installPodmanCompose = func(context.Context) error { h.bin.Add(t, "podman-compose", ""); return nil }
	if err := readyPodman(ctx, system.Podman); err != nil || os.Getenv("PODMAN_COMPOSE_PROVIDER") != "podman-compose" {
		t.Errorf("installed: %v", err)
	}
}

// TestReadyPodmanCallers checks each operation stops before it changes anything when compose
// on Podman cannot work, and the default question says no unattended.
func TestReadyPodmanCallers(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	socketUp = func(string) bool { return false }
	t.Setenv("FAIL", "podman.socket")
	o := h.options(system.Podman, "off")
	if _, _, err := Install(ctx, o); err == nil || !strings.Contains(err.Error(), "podman-compose") {
		t.Errorf("install: %v", err)
	}
	if _, err := os.Stat(h.dir); !os.IsNotExist(err) {
		t.Errorf("folder written: %v", err)
	}
	st := &state.State{Runtime: "podman", Dir: h.dir, Name: "af", Role: RoleController}
	if undo, err := Upgrade(ctx, st, "7.3.0", nil); err == nil || undo != nil {
		t.Errorf("upgrade: %v", err)
	}
	if _, err := Backup(ctx, st); err == nil {
		t.Error("backup")
	}
	if err := runCompose(ctx, st, "ps"); err == nil {
		t.Error("compose")
	}
	if _, _, err := MigrateRunner(ctx, st, "7.3.0", Migration{}); err == nil {
		t.Error("migrate")
	}
	was := ui.Unattended
	ui.Unattended = true
	t.Cleanup(func() { ui.Unattended = was })
	if ok, err := ConfirmInstall("Install?"); ok || err != nil {
		t.Errorf("default: %v %v", ok, err)
	}
}
