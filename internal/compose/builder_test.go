package compose

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ansibleforms/installer/internal/state"
	"github.com/ansibleforms/installer/internal/system"
)

// ─── the RTE builder ──────────────────────────────────────────────────────────

// calledWith tells whether a call of the fake programs contains a text anywhere.
func calledWith(h *host, part string) bool {
	for _, c := range h.bin.Calls() {
		if strings.Contains(c, part) {
			return true
		}
	}
	return false
}

// builderOptions are a builder's answers on the fake host.
func builderOptions(h *host, r RunnerOptions) Options {
	r.AppURL = "https://forms.example.com"
	return Options{Role: RoleBuilder, Runtime: system.Docker, Dir: h.dir, Name: "af-builder", Version: "7.8.0", Runner: r}
}

// TestBuilderImage checks the published image at the version, and AF_BUILDER_IMAGE instead
// when it names one.
func TestBuilderImage(t *testing.T) {
	t.Setenv("AF_BUILDER_IMAGE", "")
	if got := BuilderImage("7.8.0"); got != "ghcr.io/ansibleforms/ansibleforms-rte-builder:7.8.0" {
		t.Errorf("published: %s", got)
	}
	t.Setenv("AF_BUILDER_IMAGE", "mirror/builder:test")
	if got := builderComposeFor("7.8.0", "b1", system.Docker); !strings.Contains(got, "image: mirror/builder:test") || !strings.Contains(got, "container_name: b1\n") {
		t.Errorf("compose %s", got)
	}
}

// TestInstallBuilder checks a builder on Docker: its compose file (the image pinned, the
// security options of its rootless BuildKit, its volume, its health check), its settings
// with a join token and the controller's certificate trusted, no data folder given to the
// containers' user, its containers pulled and started, and its container waited for.
func TestInstallBuilder(t *testing.T) {
	h := newHost(t)
	t.Setenv("AF_BUILDER_IMAGE", "")
	st, res, err := Install(context.Background(), builderOptions(h, RunnerOptions{JoinToken: "afj_x", TrustAppCert: true}))
	if err != nil {
		t.Fatal(err)
	}
	if st.Role != RoleBuilder || st.Port != 0 || len(res.Token) != 32 {
		t.Errorf("state %+v, result %+v", st, res)
	}
	c, _ := os.ReadFile(filepath.Join(h.dir, "docker-compose.yml"))
	for _, want := range []string{"ansibleforms-rte-builder:7.8.0", "container_name: af-builder\n", "seccomp=unconfined", "apparmor=unconfined", "work:/home/node/work", "ansibleforms-rte-builder\", \"health"} {
		if !strings.Contains(string(c), want) {
			t.Errorf("compose lacks %s", want)
		}
	}
	env, _ := os.ReadFile(filepath.Join(h.dir, ".env"))
	for _, want := range []string{"CONTROLLER_URL=https://forms.example.com", "RTE_NAME=af-builder", "RTE_TOKEN=" + res.Token, "RTE_JOIN_TOKEN=afj_x", "CONTROLLER_TLS_VERIFY=0", "# BUILDER_MAX_JOBS=1"} {
		if !strings.Contains(string(env), want) {
			t.Errorf(".env lacks %s", want)
		}
	}
	if info, _ := os.Stat(filepath.Join(h.dir, ".env")); info.Mode().Perm() != 0o600 {
		t.Errorf(".env mode %v", info.Mode())
	}
	if h.bin.Called("docker run") || !h.bin.Called("docker compose -p af-builder up -d") || !h.bin.Called("docker inspect --format {{.State.Health.Status}} af-builder") {
		t.Errorf("calls %q", h.bin.Calls())
	}
	if _, err := os.Stat(filepath.Join(h.dir, "data")); err == nil {
		t.Error("a data folder")
	}
}

// TestInstallBuilderPodman checks a builder on rootless Podman: its container run as its root,
// privileged, with the same security options and volume, and a pull that fails (an image only
// on this server) only warned about ; on rootful Podman, the image's own user as on Docker.
func TestInstallBuilderPodman(t *testing.T) {
	h := newHost(t)
	t.Setenv("FAIL", "compose -p af-builder pull")
	o := builderOptions(h, RunnerOptions{})
	o.Runtime = system.Podman
	if _, _, err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	c, _ := os.ReadFile(filepath.Join(h.dir, "docker-compose.yml"))
	for _, want := range []string{"    user: \"0:0\"\n", "    privileged: true\n", "seccomp=unconfined", "apparmor=unconfined", "work:/home/node/work"} {
		if !strings.Contains(string(c), want) {
			t.Errorf("rootless compose lacks %s", want)
		}
	}
	if !h.bin.Called("podman compose -p af-builder pull") || !h.bin.Called("podman compose -p af-builder up -d") {
		t.Errorf("calls %q", h.bin.Calls())
	}

	geteuid = func() int { return 0 }
	if got := builderComposeFor("7.8.0", "b1", system.Podman); strings.Contains(got, "user:") || strings.Contains(got, "privileged") {
		t.Errorf("rootful compose %s", got)
	}
}

// TestInstallBuilderOthers checks a builder with its token and its name given, and neither a
// join token nor a trusted certificate: it waits for approval and checks the certificate.
func TestInstallBuilderOthers(t *testing.T) {
	h := newHost(t)
	_, res, err := Install(context.Background(), builderOptions(h, RunnerOptions{Token: "given-token-0123456789", RteName: "lab-builder"}))
	if err != nil || res.Token != "given-token-0123456789" {
		t.Fatalf("%+v, %v", res, err)
	}
	env, _ := os.ReadFile(filepath.Join(h.dir, ".env"))
	if !strings.Contains(string(env), "RTE_NAME=lab-builder") || strings.Contains(string(env), "RTE_JOIN_TOKEN") || strings.Contains(string(env), "CONTROLLER_TLS_VERIFY") {
		t.Errorf(".env %s", env)
	}
}

// TestInstallBuilderFails checks that a builder's container of that name, a folder it may not
// write in, and a builder that does not get healthy each stop it.
func TestInstallBuilderFails(t *testing.T) {
	cases := map[string]func(t *testing.T, h *host){
		"container exists": func(t *testing.T, h *host) { t.Setenv("CONTAINERS", "af-builder") },
		"files": func(t *testing.T, h *host) {
			_ = os.MkdirAll(h.dir, 0o500)
			t.Cleanup(func() { _ = os.Chmod(h.dir, 0o755) })
		},
		"settings": func(t *testing.T, h *host) {
			// the compose file written, the .env a folder it cannot be
			_ = os.MkdirAll(filepath.Join(h.dir, ".env"), 0o755)
			t.Cleanup(func() { _ = os.RemoveAll(h.dir) })
		},
		"unhealthy": func(t *testing.T, h *host) { t.Setenv("HEALTH", "starting") },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHost(t)
			setup(t, h)
			if name == "settings" {
				// a folder that is not empty is refused first : its files written directly
				if _, err := writeBuilder(builderOptions(h, RunnerOptions{})); err == nil {
					t.Error("written")
				}
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if _, _, err := Install(ctx, builderOptions(h, RunnerOptions{})); err == nil {
				t.Errorf("%s: installed", name)
			}
		})
	}
}

// TestUpgradeRollbackBuilder checks a builder moved to the new image (its compose file
// written again, its .env kept, no engine's socket), waited for, and moved back.
func TestUpgradeRollbackBuilder(t *testing.T) {
	h := newHost(t)
	st, _, err := Install(context.Background(), builderOptions(h, RunnerOptions{}))
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(h.dir, ".env"))
	undo, err := Upgrade(context.Background(), st, "7.9.0", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := os.ReadFile(filepath.Join(h.dir, "docker-compose.yml")); !strings.Contains(string(c), "rte-builder:7.9.0") {
		t.Errorf("compose %s", c)
	}
	if after, _ := os.ReadFile(filepath.Join(h.dir, ".env")); string(after) != string(before) || st.Version != "7.9.0" {
		t.Errorf(".env %s, state %+v", after, st)
	}
	if err := Rollback(context.Background(), st, undo); err != nil || st.Version != "7.8.0" {
		t.Errorf("rollback %v", err)
	}
	if c, _ := os.ReadFile(filepath.Join(h.dir, "docker-compose.yml")); !strings.Contains(string(c), "rte-builder:7.8.0") {
		t.Errorf("rolled back compose %s", c)
	}
	if calledWith(h, "stop app rte") || calledWith(h, "mysqldb") {
		t.Errorf("calls %q", h.bin.Calls())
	}
	if prep, err := Prepare(context.Background(), st, "7.9.0"); prep != nil || err != nil {
		t.Errorf("prepare %+v, %v", prep, err)
	}
}

// TestBuilderBackupStatusUninstall checks a builder has nothing to back up, shows its
// containers only, and is uninstalled : kept, then purged with its volume and its folder.
func TestBuilderBackupStatusUninstall(t *testing.T) {
	ctx := context.Background()
	h := newHost(t)
	st, _, err := Install(ctx, builderOptions(h, RunnerOptions{}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Backup(ctx, st); err == nil {
		t.Error("backed up")
	}
	if err := Status(ctx, st); err != nil {
		t.Error(err)
	}
	if err := Uninstall(ctx, st, false); err != nil || calledWith(h, "down --volumes") {
		t.Errorf("kept: %v", err)
	}
	if _, err := os.Stat(h.dir); err != nil {
		t.Error("folder gone")
	}
	_ = st.Save()
	if err := Uninstall(ctx, st, true); err != nil || !h.bin.Called("docker compose -p af-builder down --volumes") || calledWith(h, "busybox") {
		t.Errorf("purged: %v, %q", err, h.bin.Calls())
	}
	if _, err := os.Stat(h.dir); err == nil {
		t.Error("folder kept")
	}
}

// TestBuilderPurgeFails checks a purge that cannot delete the folder says so.
func TestBuilderPurgeFails(t *testing.T) {
	h := newHost(t)
	st := &state.State{Mode: state.Compose, Role: RoleBuilder, Runtime: "docker", Dir: filepath.Join(h.dir, "sub"), Name: "b"}
	put(t, st.Dir, map[string]string{"docker-compose.yml": "x"})
	readOnly(t, st.Dir)
	if err := Uninstall(context.Background(), st, true); err == nil {
		t.Error("purged")
	}
}

// TestAgentRoles checks the roles that dial a controller and the container each is waited on.
func TestAgentRoles(t *testing.T) {
	if !agent(RoleRunner) || !agent(RoleBuilder) || agent(RoleController) || agent("") {
		t.Error("agent")
	}
	if agentContainer("r", RoleRunner) != "r_rte" || agentContainer("b", RoleBuilder) != "b" {
		t.Error("agentContainer")
	}
}
