package native

import (
	"archive/tar"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ansibleforms/installer/internal/compose"
	"github.com/ansibleforms/installer/internal/state"
	"github.com/ansibleforms/installer/internal/system"
)

// ─── a Builder's server, faked ────────────────────────────────────────────────

// builderServer is a fake server (newServer) whose GitHub serves the builder's releases 7.9.0
// and 7.10.0 with their SHA256SUMS, and BuildKit's archive at BuildkitVersion with its sum
// pinned for the test ; files is what it serves, for a test to change.
type builderServer struct {
	*fakeServer
	files map[string][]byte
}

// newBuilderServer sets a Builder's fake server up.
//
// Args:
//
//	t: the test.
//
// Returns:
//
//	The server ; its dir is where the Builder goes (not made yet).
func newBuilderServer(t *testing.T) *builderServer {
	t.Helper()
	s := &builderServer{fakeServer: newServer(t)}
	binary := []byte("#!/bin/sh\necho builder\n")
	bk := archive(t,
		entry{name: "bin/", kind: tar.TypeDir, mode: 0o755},
		entry{name: "bin/buildkitd", kind: tar.TypeReg, body: "#!/bin/sh\n", mode: 0o755},
		entry{name: "bin/buildkit-runc", kind: tar.TypeReg, body: "#!/bin/sh\n", mode: 0o755},
	)
	s.files = map[string][]byte{
		"/moby/buildkit/releases/download/" + BuildkitVersion + "/buildkit-" + BuildkitVersion + ".linux-amd64.tar.gz": bk,
	}
	for _, v := range []string{"7.9.0", "7.10.0"} {
		base := "/" + BuilderRepo + "/releases/download/" + v + "/"
		s.files[base+"ansibleforms-rte-builder_linux_amd64"] = binary
		// a binary-mode line for the other architecture, as sha256sum -b writes it
		s.files[base+"SHA256SUMS"] = []byte(sum(binary) + "  ansibleforms-rte-builder_linux_amd64\n" + sum(binary) + " *ansibleforms-rte-builder_linux_arm64\n")
	}
	githubBase = files(t, s.files)
	was := buildkitSums
	buildkitSums = map[string]string{"amd64": sum(bk)}
	t.Cleanup(func() { buildkitSums = was })
	return s
}

// options are a Builder's answers, its probes on a port that takes connections.
func (s *builderServer) options(t *testing.T) compose.Options {
	return compose.Options{Role: compose.RoleBuilder, Dir: s.dir, Name: "bx", Version: "7.9.0", Port: listen(t),
		Runner: compose.RunnerOptions{AppURL: "https://app"}}
}

// installedBuilder installs a Builder on a fake server.
//
// Args:
//
//	t: the test.
//
// Returns:
//
//	The server and the installation's state.
func installedBuilder(t *testing.T) (*builderServer, *state.State) {
	t.Helper()
	s := newBuilderServer(t)
	st, _, err := Install(context.Background(), s.options(t))
	if err != nil {
		t.Fatal(err)
	}
	return s, st
}

// ─── install ──────────────────────────────────────────────────────────────────

// TestInstallBuilder checks a Builder installed: its packages, its user, its release with the
// builder's binary and BuildKit, its settings, BuildKit's unit and the builder's, both
// enabled, BuildKit first, and its state.
func TestInstallBuilder(t *testing.T) {
	s := newBuilderServer(t)
	o := s.options(t)
	o.Runner.JoinToken, o.Runner.TrustAppCert, o.Runner.Token, o.Runner.RteName = "afj_x", true, "given-token-0123456789", "builder-7"
	st, res, err := Install(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode != state.Native || st.Role != compose.RoleBuilder || st.Port != o.Port || res.Token != "given-token-0123456789" {
		t.Errorf("state %+v, result %+v", st, res)
	}
	l := layout{dir: s.dir, name: "bx"}
	for _, p := range []string{
		filepath.Join(l.release("7.9.0"), builderBinary),
		filepath.Join(l.release("7.9.0"), "buildkit", "buildkitd"),
		filepath.Join(l.release("7.9.0"), "buildkit", "buildkit-runc"),
		filepath.Join(l.current(), builderBinary),
		l.data(), l.buildkitState(), l.unitPath("builder"), l.unitPath("buildkitd"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if info, _ := os.Stat(filepath.Join(l.release("7.9.0"), builderBinary)); info == nil || info.Mode().Perm()&0o111 == 0 {
		t.Error("the builder is not executable")
	}
	env, _ := os.ReadFile(l.env("builder"))
	for _, want := range []string{"CONTROLLER_URL=https://app", "RTE_NAME=builder-7", "RTE_TOKEN=given-token-0123456789", "RTE_JOIN_TOKEN=afj_x",
		"CONTROLLER_TLS_VERIFY=0", "BUILDER_WORK_PATH=" + l.data(), "BUILDKIT_HOST=unix:///run/buildkit/buildkitd.sock", "LISTEN_HOST=127.0.0.1", "# BUILDER_MAX_JOBS=1"} {
		if !strings.Contains(string(env), want+"\n") {
			t.Errorf("builder.env lacks %s:\n%s", want, env)
		}
	}
	unit, _ := os.ReadFile(l.unitPath("builder"))
	for _, want := range []string{"User=bx", "Requires=ansibleforms-buildkitd.service", "ExecStart=" + s.dir + "/current/ansibleforms-rte-builder", "EnvironmentFile=" + s.dir + "/builder.env"} {
		if !strings.Contains(string(unit), want+"\n") {
			t.Errorf("the builder's unit lacks %s", want)
		}
	}
	bk, _ := os.ReadFile(l.unitPath("buildkitd"))
	if !strings.Contains(string(bk), "buildkitd --addr unix:///run/buildkit/buildkitd.sock --group bx --root "+s.dir+"/buildkit") ||
		strings.Contains(string(bk), "User=") || filepath.Base(l.unitPath("buildkitd")) != "ansibleforms-buildkitd.service" {
		t.Errorf("BuildKit's unit:\n%s", bk)
	}
	calls := strings.Join(s.bin.Calls(), "\n")
	first, then := strings.Index(calls, "enable --now ansibleforms-buildkitd"), strings.Index(calls, "enable --now bx")
	if first < 0 || then < first || !s.bin.Called("useradd --system") || !s.bin.Called("chown root:bx "+l.env("builder")) {
		t.Errorf("calls %q", s.bin.Calls())
	}
	if s.bin.Called("mariadb") {
		t.Error("a Builder has no database")
	}
	if _, err := state.Load(); err != nil {
		t.Errorf("state %v", err)
	}
}

// TestInstallBuilderDefaults checks a Builder without a token, a name or a port of its own:
// all three made for it, and a builder that never listens on its port.
func TestInstallBuilderDefaults(t *testing.T) {
	s := newBuilderServer(t)
	o := s.options(t)
	o.Port = 0
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	st, res, err := Install(ctx, o)
	if err == nil || st == nil || st.Port == 0 || len(res.Token) < 16 {
		t.Fatalf("state %+v, result %+v, %v", st, res, err)
	}
	env, _ := os.ReadFile(layout{dir: s.dir}.env("builder"))
	if !strings.Contains(string(env), "RTE_NAME=bx\n") || strings.Contains(string(env), "RTE_JOIN_TOKEN") || strings.Contains(string(env), "TLS_VERIFY") {
		t.Errorf("builder.env %s", env)
	}
}

// TestInstallBuilderFails checks that each step of a Builder that fails stops the
// installation with its error.
func TestInstallBuilderFails(t *testing.T) {
	cases := map[string]func(t *testing.T, s *builderServer, o *compose.Options){
		"unit exists": func(t *testing.T, s *builderServer, o *compose.Options) {
			_ = os.WriteFile(layout{name: "bx"}.unitPath("buildkitd"), nil, 0o644)
		},
		"packages": func(t *testing.T, s *builderServer, o *compose.Options) { t.Setenv("FAIL", "apt-get update") },
		"folder": func(t *testing.T, s *builderServer, o *compose.Options) {
			parent := filepath.Dir(s.dir)
			_ = os.Chmod(parent, 0o500)
			t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
		},
		"user":       func(t *testing.T, s *builderServer, o *compose.Options) { t.Setenv("FAIL", "useradd") },
		"no release": func(t *testing.T, s *builderServer, o *compose.Options) { o.Version = "9.9.9" },
		"switch": func(t *testing.T, s *builderServer, o *compose.Options) {
			hook(t, "useradd", `/bin/mkdir -p "$DIR/current.new/full"`)
		},
		"data": func(t *testing.T, s *builderServer, o *compose.Options) {
			hook(t, "useradd", `/bin/touch "$DIR/data"`)
		},
		"buildkit state": func(t *testing.T, s *builderServer, o *compose.Options) {
			hook(t, "useradd", `/bin/touch "$DIR/buildkit"`)
		},
		"settings": func(t *testing.T, s *builderServer, o *compose.Options) {
			hook(t, "useradd", `/bin/mkdir -p "$DIR/builder.env/x"`)
		},
		"own": func(t *testing.T, s *builderServer, o *compose.Options) { t.Setenv("FAIL", "chown -R") },
		"units": func(t *testing.T, s *builderServer, o *compose.Options) {
			hook(t, "chown root:bx", `/bin/chmod 0500 "`+unitDir+`"`)
			t.Cleanup(func() { _ = os.Chmod(unitDir, 0o755) })
		},
		"daemon-reload": func(t *testing.T, s *builderServer, o *compose.Options) { t.Setenv("FAIL", "systemctl daemon-reload") },
		"enable": func(t *testing.T, s *builderServer, o *compose.Options) {
			t.Setenv("FAIL", "enable --now ansibleforms-buildkitd")
		},
		"state": func(t *testing.T, s *builderServer, o *compose.Options) {
			file := filepath.Join(t.TempDir(), "file")
			_ = os.WriteFile(file, nil, 0o600)
			t.Setenv("XDG_CONFIG_HOME", file)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			s := newBuilderServer(t)
			o := s.options(t)
			setup(t, s, &o)
			if _, _, err := Install(context.Background(), o); err == nil {
				t.Errorf("%s: installed", name)
			}
		})
	}
}

// ─── the release ──────────────────────────────────────────────────────────────

// TestPrepareBuilder checks a release already there used as it is, and each step of one that
// fails: its folder, a release without binaries, one whose sums lack this architecture, and
// BuildKit.
func TestPrepareBuilder(t *testing.T) {
	ctx := context.Background()
	s := newBuilderServer(t)
	l := layout{dir: s.dir, name: "bx"}
	_ = os.MkdirAll(l.release("7.9.0"), 0o755)
	_ = os.WriteFile(filepath.Join(l.release("7.9.0"), ".complete"), nil, 0o644)
	if err := prepareBuilder(ctx, l, "7.9.0"); err != nil {
		t.Errorf("complete release: %v", err)
	}
	if _, err := os.Stat(filepath.Join(l.release("7.9.0"), builderBinary)); err == nil {
		t.Error("a complete release downloaded again")
	}

	cases := map[string]func(t *testing.T, s *builderServer, l layout) string{
		"folder": func(t *testing.T, s *builderServer, l layout) string {
			_ = os.MkdirAll(s.dir, 0o755)
			_ = os.WriteFile(l.releases(), nil, 0o644)
			return "7.9.0"
		},
		"no binaries": func(t *testing.T, s *builderServer, l layout) string { return "7.8.0" },
		"another architecture": func(t *testing.T, s *builderServer, l layout) string {
			s.files["/"+BuilderRepo+"/releases/download/7.9.0/SHA256SUMS"] = []byte("ffff  ansibleforms-rte-builder_linux_s390x\n")
			return "7.9.0"
		},
		"buildkit": func(t *testing.T, s *builderServer, l layout) string {
			buildkitSums["amd64"] = "0000"
			return "7.9.0"
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			s := newBuilderServer(t)
			l := layout{dir: s.dir, name: "bx"}
			v := setup(t, s, l)
			err := prepareBuilder(ctx, l, v)
			if err == nil {
				t.Fatalf("%s: prepared", name)
			}
			if name == "no binaries" && !strings.Contains(err.Error(), "7.8.0") {
				t.Errorf("no binaries: %v", err)
			}
		})
	}
}

// hooked serves a Builder's files as files does, running a hook before it serves the path
// named.
//
// Args:
//
//	t: the test.
//	s: the server whose files it serves.
//	path: the path that runs the hook.
//	hook: what it does.
func hooked(t *testing.T, s *builderServer, path string, hook func()) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == path {
			hook()
		}
		b, ok := s.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	githubBase = srv.URL
}

// TestPrepareBuilderLinks checks a release whose link to BuildKit, or whose mark of a
// complete release, cannot be written.
func TestPrepareBuilderLinks(t *testing.T) {
	ctx := context.Background()
	for name, path := range map[string]string{
		"buildkit link": "/" + BuilderRepo + "/releases/download/7.9.0/ansibleforms-rte-builder_linux_amd64",
		"complete":      "/moby/buildkit/releases/download/" + BuildkitVersion + "/buildkit-" + BuildkitVersion + ".linux-amd64.tar.gz",
	} {
		t.Run(name, func(t *testing.T) {
			s := newBuilderServer(t)
			l := layout{dir: s.dir, name: "bx"}
			block := map[string]string{"buildkit link": "buildkit", "complete": ".complete"}[name]
			hooked(t, s, path, func() { _ = os.MkdirAll(filepath.Join(l.release("7.9.0"), block, "x"), 0o755) })
			if err := prepareBuilder(ctx, l, "7.9.0"); err == nil {
				t.Errorf("%s: prepared", name)
			}
		})
	}
}

// TestInstallBuildkit checks BuildKit already there, an architecture without a pinned sum, a
// runtimes folder that cannot be made, and a folder in the way of the new one.
func TestInstallBuildkit(t *testing.T) {
	ctx := context.Background()
	s := newBuilderServer(t)
	l := layout{dir: s.dir, name: "bx"}
	dir, err := installBuildkit(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := installBuildkit(ctx, l); err != nil || again != dir {
		t.Errorf("again: %s, %v", again, err)
	}
	if _, err := installBuildkit(ctx, layout{dir: system.OSReleasePath}); err == nil {
		t.Error("runtimes under a file")
	}
	in := layout{dir: filepath.Join(t.TempDir(), "in"), name: "bx"}
	_ = os.MkdirAll(filepath.Join(in.runtime(), "buildkit-"+BuildkitVersion, "other"), 0o755)
	if _, err := installBuildkit(ctx, in); err == nil {
		t.Error("a folder in the way")
	}
	system.GOARCH = "arm64"
	if _, err := installBuildkit(ctx, layout{dir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "arm64") {
		t.Errorf("no sum for arm64: %v", err)
	}
}

// TestFetchBinary checks each way a binary's download fails: its sums missing or down, the
// program not listed or missing, a body cut short, a file that cannot be made, a checksum
// that differs and a folder in the way.
func TestFetchBinary(t *testing.T) {
	ctx := context.Background()
	body := []byte("program")
	web := files(t, map[string][]byte{
		"/ok/SHA256SUMS":      []byte(sum(body) + "  prog\n"),
		"/ok/prog":            body,
		"/gone/SHA256SUMS":    []byte(sum(body) + "  prog\n"),
		"/bad/SHA256SUMS":     []byte("0000  prog\n"),
		"/bad/prog":           body,
		"/missing/SHA256SUMS": []byte("bad line\n"),
		// /short answers 1000 bytes and sends 5
		"/SHA256SUMS": []byte(sum(body) + "  short\n"),
	})
	dir := t.TempDir()
	if err := fetchBinary(ctx, web+"/ok", "prog", filepath.Join(dir, "prog")); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ base, name, dest string }{
		"no sums":     {web + "/none", "prog", filepath.Join(dir, "a")},
		"server down": {web + "/broken", "prog", filepath.Join(dir, "a")},
		"not listed":  {web + "/missing", "prog", filepath.Join(dir, "a")},
		"no program":  {web + "/gone", "prog", filepath.Join(dir, "a")},
		"no folder":   {web + "/ok", "prog", filepath.Join(dir, "none", "a")},
		"checksum":    {web + "/bad", "prog", filepath.Join(dir, "a")},
		"cut short":   {web, "short", filepath.Join(dir, "a")},
		"in the way":  {web + "/ok", "prog", dir},
	} {
		if err := fetchBinary(ctx, c.base, c.name, c.dest); err == nil {
			t.Errorf("%s: fetched", name)
		}
	}
}

// TestPruneBuildkit checks the BuildKits no release links to deleted, the one in use and the
// other runtimes kept.
func TestPruneBuildkit(t *testing.T) {
	l := layout{dir: t.TempDir(), name: "bx"}
	for _, d := range []string{"buildkit-v1", "buildkit-v2", "node-v26"} {
		_ = os.MkdirAll(filepath.Join(l.runtime(), d), 0o755)
	}
	_ = os.MkdirAll(l.release("7.9.0"), 0o755)
	_ = os.Symlink(filepath.Join(l.runtime(), "buildkit-v2"), filepath.Join(l.release("7.9.0"), "buildkit"))
	_ = os.MkdirAll(l.release("7.8.0"), 0o755)
	pruneBuildkit(l)
	for d, kept := range map[string]bool{"buildkit-v1": false, "buildkit-v2": true, "node-v26": true} {
		if _, err := os.Stat(filepath.Join(l.runtime(), d)); (err == nil) != kept {
			t.Errorf("%s kept: %v", d, err == nil)
		}
	}
	pruneBuildkit(layout{dir: filepath.Join(l.dir, "none")})
}

// ─── upgrade and the rest ─────────────────────────────────────────────────────

// TestUpgradeBuilder checks an upgrade: the new release next to the old one, the units
// written again, both services moved to it, the old releases and BuildKits pruned, the state
// saved ; then a rollback to the version before, without a database.
func TestUpgradeBuilder(t *testing.T) {
	s, st := installedBuilder(t)
	l := layout{dir: s.dir, name: "bx"}
	_ = os.MkdirAll(l.release("7.1.0"), 0o755)
	_ = os.MkdirAll(filepath.Join(l.runtime(), "buildkit-v0.1.0"), 0o755)
	undo, err := Upgrade(context.Background(), st, "7.10.0")
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != "7.10.0" || currentVersion(l) != "7.10.0" || undo.Version != "7.9.0" || undo.Dump != "" {
		t.Errorf("state %+v, undo %+v", st, undo)
	}
	for p, kept := range map[string]bool{
		l.release("7.1.0"): false, l.release("7.9.0"): true, filepath.Join(l.runtime(), "buildkit-v0.1.0"): false,
		filepath.Join(l.runtime(), "buildkit-"+BuildkitVersion): true,
	} {
		if _, err := os.Stat(p); (err == nil) != kept {
			t.Errorf("%s kept: %v", p, err == nil)
		}
	}
	if !s.bin.Called("systemctl stop ansibleforms-buildkitd bx") || !s.bin.Called("systemctl start ansibleforms-buildkitd bx") {
		t.Errorf("calls %q", s.bin.Calls())
	}
	if err := Rollback(context.Background(), st, undo); err != nil || st.Version != "7.9.0" || currentVersion(l) != "7.9.0" {
		t.Errorf("rollback %v, %+v", err, st)
	}
	if s.bin.Called("mariadb") {
		t.Error("a Builder has no database")
	}
}

// TestUpgradeBuilderFails checks that each step that fails stops a Builder's upgrade, with
// what a rollback needs once the services were touched.
func TestUpgradeBuilderFails(t *testing.T) {
	cases := map[string]func(t *testing.T, s *builderServer, st *state.State) string{
		"release": func(t *testing.T, s *builderServer, st *state.State) string { return "9.9.9" },
		"own": func(t *testing.T, s *builderServer, st *state.State) string {
			t.Setenv("FAIL", "chown -R")
			return "7.10.0"
		},
		"units": func(t *testing.T, s *builderServer, st *state.State) string {
			p := layout{name: "bx"}.unitPath("builder")
			_ = os.Remove(p)
			_ = os.MkdirAll(filepath.Join(p, "x"), 0o755)
			return "7.10.0"
		},
		"daemon-reload": func(t *testing.T, s *builderServer, st *state.State) string {
			t.Setenv("FAIL", "systemctl daemon-reload")
			return "7.10.0"
		},
		"stop": func(t *testing.T, s *builderServer, st *state.State) string {
			t.Setenv("FAIL", "systemctl stop")
			return "7.10.0"
		},
		"switch": func(t *testing.T, s *builderServer, st *state.State) string {
			hook(t, "systemctl stop", `/bin/mkdir -p "$DIR/current.new/full"`)
			return "7.10.0"
		},
		"start": func(t *testing.T, s *builderServer, st *state.State) string {
			t.Setenv("FAIL", "systemctl start")
			return "7.10.0"
		},
		"state": func(t *testing.T, s *builderServer, st *state.State) string {
			file := filepath.Join(t.TempDir(), "file")
			_ = os.WriteFile(file, nil, 0o600)
			t.Setenv("XDG_CONFIG_HOME", file)
			return "7.10.0"
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			s, st := installedBuilder(t)
			to := setup(t, s, st)
			if _, err := Upgrade(context.Background(), st, to); err == nil {
				t.Errorf("%s: upgraded", name)
			}
		})
	}
	t.Run("port", func(t *testing.T) {
		s, st := installedBuilder(t)
		_ = os.Remove(layout{dir: s.dir}.env("builder"))
		st.Port = 1
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if _, err := Upgrade(ctx, st, "7.10.0"); err == nil {
			t.Error("a builder that does not listen")
		}
	})
}

// TestBuilderStatusAndUninstall checks a Builder's services shown with its port from its
// settings or its state, no backup, and its uninstall: the services removed, and with purge
// its folder and its user, never a database.
func TestBuilderStatusAndUninstall(t *testing.T) {
	ctx := context.Background()
	s, st := installedBuilder(t)
	if err := Status(ctx, st); err != nil {
		t.Error(err)
	}
	if !s.bin.Called("systemctl status --no-pager --lines=0 ansibleforms-buildkitd bx") {
		t.Errorf("calls %q", s.bin.Calls())
	}
	_ = os.Remove(layout{dir: s.dir}.env("builder"))
	st.Port = 1
	if err := Status(ctx, st); err != nil {
		t.Error(err)
	}
	if _, err := Backup(ctx, st); err == nil {
		t.Error("a Builder backed up")
	}
	if err := Uninstall(ctx, st, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.dir); err == nil || !s.bin.Called("userdel bx") || s.bin.Called("mariadb") ||
		!s.bin.Called("systemctl disable --now ansibleforms-buildkitd") || !s.bin.Called("systemctl disable --now bx") {
		t.Errorf("not purged: %q", s.bin.Calls())
	}
	for _, service := range []string{"buildkitd", "builder"} {
		if _, err := os.Stat(layout{name: "bx"}.unitPath(service)); err == nil {
			t.Errorf("the %s unit stayed", service)
		}
	}
	s2, st2 := installedBuilder(t)
	if err := Uninstall(ctx, st2, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(layout{dir: s2.dir}.data()); err != nil {
		t.Error("the data went without purge")
	}
}
