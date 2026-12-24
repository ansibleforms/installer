package compose

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ansibleforms/installer/internal/state"
	"github.com/ansibleforms/installer/internal/system"
)

// ─── a Runner of 7.2 moved to a socket mode : its files ───────────────────────

// the token the 7.2 RTE had (RTE_TOKEN in its .env), kept by the move
const token72 = "the-72-rte-token-0123456789"

// readFile reads a file of a test, its content as text.
func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// put writes files under a folder.
func put(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// runner72 is the folder of a 7.2 RTE set up by hand in database mode (the fixtures), with an
// ansible.cfg of its own, and a local copy of the docker repository to take the files from.
func runner72(t *testing.T) (*state.State, Migration) {
	t.Helper()
	wasGID := socketGID
	socketGID = func(string) (int, error) { return 998, nil }
	t.Cleanup(func() { socketGID = wasGID })
	repo := t.TempDir()
	put(t, repo, map[string]string{
		"docker-compose.yml":       "services: {}\n",
		"data/ansible/ansible.cfg": "[defaults]\n# the repository's\n",
		"data/ansible/roles/.keep": "",
		"data/ssh/.gitignore":      "*\n",
		"data/git/.gitconfig":      "[user]\n",
		"data/seed.yaml":           "# seed\n",
	})
	was := Source
	Source = repo
	t.Cleanup(func() { Source = was })

	dir := t.TempDir()
	put(t, dir, map[string]string{
		"docker-compose.yml":          read(t, "compose-7.2-rte.yml"),
		".env":                        read(t, "env-7.2-rte.env"),
		"docker-compose.override.yml": "services:\n  rte:\n    mem_limit: 2g\n",
		"data/ansible/ansible.cfg":    "[defaults]\nforks = 50\n",
	})
	st := &state.State{Mode: state.Compose, Role: RoleRunner, Runtime: "docker", Dir: dir, Name: "af", Project: "rte", Version: "7.2.0", Port: 8000, DatabaseMode: true}
	m := Migration{
		OldProject: "rte", OldContainers: []string{"af_rte"}, OldComposeFile: filepath.Join(dir, "docker-compose.yml"),
		Settings:   map[string]string{"RTE_MAX_JOBS": "4", "HTTPS_PROXY": "http://proxy.example.com:3128"},
		RunnerName: "rte72.example.com", OldRunnerName: "rte72.example.com", Token: token72,
		AppURL: "https://forms.example.com", Mode: "outbound", Port: 8001,
	}
	return st, m
}

// envLines are a .env's live lines, by key.
func envLines(content string) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(content, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if k, v, ok := strings.Cut(l, "="); ok {
			out[k] = v
		}
	}
	return out
}

// outbound, the runner's token kept : the installer's Runner layout, its name and token, the
// settings carried, no database settings ; the old files saved, and put back by a rollback
func TestPrepareMigrationOutbound(t *testing.T) {
	st, m := runner72(t)
	oldCompose, oldEnv := readFile(t, filepath.Join(st.Dir, "docker-compose.yml")), readFile(t, filepath.Join(st.Dir, ".env"))
	undo, res, next, err := prepareMigration(context.Background(), st, "7.3.0", m)
	if err != nil {
		t.Fatal(err)
	}
	// the compose file : the installer's Runner, at the version, its container af_rte
	compose := readFile(t, filepath.Join(st.Dir, "docker-compose.yml"))
	if !strings.Contains(compose, "written by the AnsibleForms installer") || !strings.Contains(compose, "container_name: af_rte") || !strings.Contains(compose, "hostname: af-rte") || !strings.Contains(compose, "ansibleforms-rte-full:7.3.0") {
		t.Errorf("compose file:\n%s", compose)
	}
	// the vars files and uploads reach every job read-only, at their paths in the app ; the
	// roles and collections writable, for the Galaxy install playbook (issue #1758 of the app)
	for _, m := range []string{",/app/dist/persistent/vars:/app/dist/persistent/vars,", ",/app/dist/persistent/uploads:/app/dist/persistent/uploads\n", "/etc/ansible/roles:rw,", "/etc/ansible/collections:rw,"} {
		if !strings.Contains(compose, m) {
			t.Errorf("RTE_JOB_MOUNTS lacks %q", m)
		}
	}
	if _, err := os.Stat(filepath.Join(st.Dir, "docker-compose.override.yml")); !os.IsNotExist(err) {
		t.Errorf("the old override is still read by compose")
	}
	// the .env : the socket mode, the runner kept, the settings carried, nothing of the database
	env := envLines(readFile(t, filepath.Join(st.Dir, ".env")))
	want := map[string]string{"RTE_ENGINE": "docker", "ENGINE_SOCKET_GID": "998", "RTE_MODE": "outbound", "APP_URL": "https://forms.example.com", "RTE_NAME": "rte72.example.com",
		"RTE_TOKEN": token72, "RTE_LOCAL_PORT": "127.0.0.1:8001", "RTE_MAX_JOBS": "4", "HTTPS_PROXY": "http://proxy.example.com:3128"}
	for k, v := range want {
		if env[k] != v {
			t.Errorf(".env %s = %q, want %q", k, env[k], v)
		}
	}
	for k := range env {
		if strings.HasPrefix(k, "DB_") || k == "ENCRYPTION_SECRET" || k == "RTE_URL" || k == "RTE_JOIN_TOKEN" {
			t.Errorf(".env still sets %s", k)
		}
	}
	if info, _ := os.Stat(filepath.Join(st.Dir, ".env")); info.Mode().Perm() != 0o600 {
		t.Errorf(".env is %v, want 0600", info.Mode().Perm())
	}
	// its own ansible.cfg kept, the repository's missing files added
	if got := readFile(t, filepath.Join(st.Dir, "data/ansible/ansible.cfg")); !strings.Contains(got, "forks = 50") {
		t.Errorf("ansible.cfg replaced: %s", got)
	}
	if _, err := os.Stat(filepath.Join(st.Dir, "data/git/.gitconfig")); err != nil {
		t.Errorf("data/git/.gitconfig not added")
	}
	// what the installation becomes : its own project (af is not the old project rte)
	if next.Project != "" || next.Name != "af" || next.Port != 8001 || next.HTTPS || next.DatabaseMode || next.Version != "7.3.0" {
		t.Errorf("next %+v", next)
	}
	if undo.NewProject != "af" || st.Version != "7.2.0" || !st.DatabaseMode {
		t.Errorf("undo %+v, state %+v", undo, st)
	}
	if res.Token != token72 || res.CertFingerprint != "" {
		t.Errorf("result %+v", res)
	}
	// the backups : the old compose file, override and .env, readable by their owner only
	backups, _ := filepath.Glob(filepath.Join(st.Dir, "installer-backups", "*.7.2.0.*"))
	if len(backups) != 3 {
		t.Fatalf("backups %v", backups)
	}
	for _, b := range backups {
		if info, _ := os.Stat(b); info.Mode().Perm() != 0o600 {
			t.Errorf("%s is %v", b, info.Mode().Perm())
		}
	}
	// a rollback puts every file back as it was
	if err := restoreFiles(undo.Files); err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(st.Dir, "docker-compose.yml")) != oldCompose || readFile(t, filepath.Join(st.Dir, ".env")) != oldEnv {
		t.Errorf("the old files are not back")
	}
	if _, err := os.Stat(filepath.Join(st.Dir, "docker-compose.override.yml")); err != nil {
		t.Errorf("the override is not back")
	}
}

// inbound : served over HTTPS with a certificate of its address that the app pins, a
// certificate the folder had saved and put back ; the old project's name taken : another
func TestPrepareMigrationInbound(t *testing.T) {
	st, m := runner72(t)
	st.Name, m.OldContainers = "rte", []string{"rte_rte"}
	m.Mode, m.Host, m.Port = "inbound", "10.0.0.5", 8443
	put(t, st.Dir, map[string]string{"data/certificates/cert.pem": "the app's own certificate\n"})
	undo, res, next, err := prepareMigration(context.Background(), st, "7.3.0", m)
	if err != nil {
		t.Fatal(err)
	}
	env := envLines(readFile(t, filepath.Join(st.Dir, ".env")))
	if env["RTE_MODE"] != "inbound" || env["RTE_URL"] != "https://10.0.0.5:8443" || env["HTTPS"] != "1" || env["RTE_LOCAL_PORT"] != "8443" || env["RTE_NAME"] != "rte72.example.com" {
		t.Errorf(".env %v", env)
	}
	if res.CertFingerprint == "" || res.URL != "https://10.0.0.5:8443" {
		t.Errorf("result %+v", res)
	}
	if next.Project != "rte-socket" || undo.NewProject != "rte-socket" || !next.HTTPS {
		t.Errorf("next %+v", next)
	}
	if err := restoreFiles(undo.Files); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(st.Dir, "data/certificates/cert.pem")); got != "the app's own certificate\n" {
		t.Errorf("certificate not put back: %q", got)
	}
	if _, err := os.Stat(filepath.Join(st.Dir, "data/certificates/key.pem")); !os.IsNotExist(err) {
		t.Errorf("a key the folder did not have is left by the rollback")
	}
}

// a join token : a new runner under its own name, a new token, the join token presented once
func TestPrepareMigrationJoin(t *testing.T) {
	st, m := runner72(t)
	m.Token, m.JoinToken, m.RunnerName = "", "afj_0123456789", "rte72-socket"
	_, res, _, err := prepareMigration(context.Background(), st, "7.3.0", m)
	if err != nil {
		t.Fatal(err)
	}
	env := envLines(readFile(t, filepath.Join(st.Dir, ".env")))
	if env["RTE_JOIN_TOKEN"] != "afj_0123456789" || env["RTE_NAME"] != "rte72-socket" || env["RTE_TOKEN"] == token72 || len(env["RTE_TOKEN"]) < 16 {
		t.Errorf(".env %v", env)
	}
	if res.Token != env["RTE_TOKEN"] {
		t.Errorf("the result's token is not the .env's")
	}
}

// the old files are copied to the backups before anything changes ; a file the folder did not
// have is removed again by a rollback
func TestSaveAndRestoreFiles(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, map[string]string{"compose.yaml": "old\n"})
	paths := filesToSave(dir, filepath.Join(dir, "compose.yaml"), false)
	if len(paths) != len(composeNames)+1 {
		t.Fatalf("paths %v", paths)
	}
	saved, err := saveFiles(filepath.Join(dir, "installer-backups"), paths, "7.2.0")
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, map[string]string{"docker-compose.yml": "new\n", ".env": "new\n"})
	if err := os.Remove(filepath.Join(dir, "compose.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := restoreFiles(saved); err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(dir, "compose.yaml")) != "old\n" {
		t.Errorf("compose.yaml not back")
	}
	for _, gone := range []string{"docker-compose.yml", ".env"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Errorf("%s left by the rollback", gone)
		}
	}
}

// the old RTE's settings carried in a stable order, under a comment ; none : unchanged
func TestCarriedEnv(t *testing.T) {
	if got := carriedEnv("A=1\n", nil); got != "A=1\n" {
		t.Errorf("no settings : %q", got)
	}
	got := carriedEnv("A=1", map[string]string{"TZ": "UTC", "RTE_MAX_JOBS": "4"})
	if !strings.HasSuffix(got, "# carried over from the RTE of 7.2 (database mode)\nRTE_MAX_JOBS=4\nTZ=UTC\n") || !strings.HasPrefix(got, "A=1\n") {
		t.Errorf("carried : %q", got)
	}
}

// the new project beside the old one, never the old one itself
func TestNewProjectName(t *testing.T) {
	if NewProjectName("af", "rte") != "af" || NewProjectName("rte", "rte") != "rte-socket" {
		t.Errorf("NewProjectName")
	}
}

// what the new RTE's log says of its connection : the texts of 7.3 to 7.7 ("the app"), then
// those of 7.8.0 and later ("the controller"), of the RTE in Node.js and of the Go Runner
func TestConnection(t *testing.T) {
	cases := []struct{ log, want string }{
		{"", ""},
		{"2026-10-18 notice: RTE 'rte72': dialing the app at wss://forms.example.com/api/v2/rte/socket\n", ""},
		{"notice: RTE 'rte72': dialing the app\nnotice: RTE 'rte72': connected to the app (node af-forms-443)\n", connConnected},
		// an unknown name : it asked to join and waits
		{"notice: RTE 'rte72': connected to the app (node af-1)\nwarning: RTE 'rte72': waiting for an admin to approve it under Connections > Runners (fingerprint ab12-cd34)\n", connPending},
		{"warning: RTE 'rte72': asked to join as inbound runner 'rte72': the app dials it once an admin approves it\n", connPending},
		// refused : the seed, the token
		{"warning: RTE 'rte72': the app refused the socket (409): {\"error\":\"runner 'rte72' is managed by the config seed in database mode: set rte_mode: outbound for it in the seed\"}\n", connRefused},
		{"error: RTE 'rte72': the app refused the registration (401): the token of RTE 'rte72' is not the one stored for its runner\r\n", connRefused},
		{"warning: RTE 'rte72': cannot reach the app: the app refused this RTE's token (HTTP 401): check RTE_TOKEN\n", connRefused},
		// from 7.8.0 : the controller, and a Runner
		{"2026-12-24T10:00:00.000Z notice: Runner 'rte72': dialing the controller at wss://forms.example.com/api/v2/rte/socket\n", ""},
		{"notice: RTE 'rte72': connected to the controller (node af-1)\n", connConnected},
		{"2026-12-24T10:00:00.000Z notice: Runner 'rte72': connected to the controller (node af-1)\n", connConnected},
		{"error: not connected to the controller: the job's files cannot be fetched\n", ""},
		{"notice: Runner 'rte72': connected to the controller (node af-1)\nwarning: Runner 'rte72': waiting for an admin to approve it in Connections > Runners (token ab12-cd34)\n", connPending},
		{"warning: Runner 'rte72': asked to join as inbound runner 'rte72': the controller dials it once an admin approves it\n", connPending},
		{"warning: Runner 'rte72': cannot reach the controller at wss://forms.example.com: the controller refused this runner's token (HTTP 401): check RTE_TOKEN: dialing again in 5 minute(s)\n", connRefused},
		{"warning: Runner 'rte72': the controller refused this runner (4403): dialing again in 5 minute(s), or restart it once an admin acted\n", connRefused},
		{"error: Runner 'rte72': the controller refused the registration (409): a runner of that name exists\n", connRefused},
	}
	for _, c := range cases {
		got, line := Connection(c.log)
		if got != c.want {
			t.Errorf("Connection(%q) = %q, want %q", c.log, got, c.want)
		}
		if got == connRefused && !strings.Contains(line, "refused") {
			t.Errorf("the refusal's line is not said: %q", line)
		}
		if strings.Contains(line, token72) {
			t.Errorf("a token in what is said")
		}
	}
}

// a rollback after the new RTE connected : refused, the app moved the runner already
func TestRollbackAfterConnected(t *testing.T) {
	err := RollbackMigration(context.Background(), &state.State{Runtime: "docker"}, &MigrationUndo{Connected: true, RunnerName: "rte72"})
	if err == nil || !strings.Contains(err.Error(), "rte72") {
		t.Fatalf("err = %v", err)
	}
}

// the old containers by the names they have now : renamed aside or not
func TestUndoCurrent(t *testing.T) {
	u := &MigrationUndo{OldContainers: []string{"af_rte", "af_other"}, Renamed: map[string]string{"af_rte-old": "af_rte"}}
	if got := strings.Join(u.current(), ","); got != "af_rte-old,af_other" {
		t.Errorf("current = %s", got)
	}
}

// ─── the move, on a fake host ─────────────────────────────────────────────────

// TestMigrateRunnerOutbound checks a Runner of 7.2 moved outbound: its files saved, its old
// container set aside, the new one started and connected, the old ones removed, its state.
func TestMigrateRunnerOutbound(t *testing.T) {
	h := newHost(t)
	st, m := runner72(t)
	t.Setenv("LOGS", "x\nnotice: Runner 'rte72': connected to the controller (node af-1)\n")
	undo, res, err := MigrateRunner(context.Background(), st, "7.3.0", m)
	if err != nil {
		t.Fatal(err)
	}
	if !undo.Connected || res.Token != token72 || st.Version != "7.3.0" || st.DatabaseMode {
		t.Errorf("undo %+v, state %+v", undo, st)
	}
	if !h.bin.Called("docker rename af_rte af_rte-old") || !h.bin.Called("docker rm af_rte-old") {
		t.Errorf("calls %q", h.bin.Calls())
	}
	env, _ := os.ReadFile(filepath.Join(st.Dir, ".env"))
	if !strings.Contains(string(env), "RTE_MAX_JOBS=4") {
		t.Errorf(".env %s", env)
	}
}

// TestMigrateRunnerInbound checks a Runner moved inbound on Podman whose port is taken: the
// old container stopped first, the removal and the systemd unit that fail only warn.
func TestMigrateRunnerInbound(t *testing.T) {
	newHost(t)
	st, m := runner72(t)
	st.Runtime = "podman"
	m.Mode, m.Host, m.Port, m.OldContainers = "inbound", "10.0.0.5", listenPort(t), []string{"old_rte"}
	t.Setenv("LOGS", "notice: Runner 'rte72': connected to the controller (node af-1)")
	t.Setenv("FAIL", "podman rm")
	_ = os.Remove(filepath.Join(os.Getenv("PATH"), "systemctl"))
	if _, _, err := MigrateRunner(context.Background(), st, "7.3.0", m); err != nil {
		t.Fatal(err)
	}
	st, m = runner72(t)
	m.Mode, m.Host, m.Port = "inbound", "10.0.0.5", 1
	t.Setenv("FAIL", "docker stop")
	t.Setenv("LOGS", "notice: Runner 'rte72': connected to the controller (node af-1)")
	if _, _, err := MigrateRunner(context.Background(), st, "7.3.0", m); err != nil {
		t.Errorf("the old ones not stopped only warn: %v", err)
	}
}

// listenPort opens a port, taken for the rest of the test.
func listenPort(t *testing.T) int {
	l, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l.Addr().(*net.TCPAddr).Port
}

// TestMigrateRunnerFails checks each step of the move that fails.
func TestMigrateRunnerFails(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, st *state.State, m *Migration){
		"files":  func(t *testing.T, st *state.State, m *Migration) { Source = filepath.Join(t.TempDir(), "none") },
		"own":    func(t *testing.T, st *state.State, m *Migration) { t.Setenv("FAIL", "docker run") },
		"rename": func(t *testing.T, st *state.State, m *Migration) { t.Setenv("FAIL", "docker rename") },
		"pull":   func(t *testing.T, st *state.State, m *Migration) { t.Setenv("FAIL", "pull --ignore-pull-failures") },
		"stop": func(t *testing.T, st *state.State, m *Migration) {
			m.Mode, m.Host, m.Port = "inbound", "10.0.0.5", listenPort(t)
			t.Setenv("FAIL", "docker stop")
		},
		"up":      func(t *testing.T, st *state.State, m *Migration) { t.Setenv("FAIL", " up -d") },
		"refused": func(t *testing.T, st *state.State, m *Migration) { t.Setenv("LOGS", "Runner 'rte72': the controller refused this runner (4403)") },
		"state": func(t *testing.T, st *state.State, m *Migration) {
			t.Setenv("LOGS", "notice: Runner 'rte72': connected to the controller (node af-1)")
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(st.Dir, ".env"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			newHost(t)
			st, m := runner72(t)
			setup(t, st, &m)
			if _, _, err := MigrateRunner(context.Background(), st, "7.3.0", m); err == nil {
				t.Errorf("%s: moved", name)
			}
		})
	}
}

// TestRollbackMigrationSteps checks a rollback: the new project down, the files back, the
// old container renamed back and started ; and each step that fails.
func TestRollbackMigrationSteps(t *testing.T) {
	ctx := context.Background()
	h := newHost(t)
	st, _ := runner72(t)
	dir := t.TempDir()
	undo := &MigrationUndo{Version: "7.2.0", NewProject: "af", Renamed: map[string]string{"af_rte-old": "af_rte"}, OldContainers: []string{"af_rte"},
		Files: []SavedFile{{Path: filepath.Join(dir, "gone"), Missing: true}, {Path: filepath.Join(dir, "kept"), Content: []byte("k"), Mode: 0o644}}}
	if err := RollbackMigration(ctx, st, undo); err != nil {
		t.Fatal(err)
	}
	if !h.bin.Called("docker compose -p af down") || !h.bin.Called("docker rename af_rte-old af_rte") || !h.bin.Called("docker start af_rte") {
		t.Errorf("calls %q", h.bin.Calls())
	}
	if err := RollbackMigration(ctx, st, &MigrationUndo{Renamed: map[string]string{}}); err != nil {
		t.Errorf("nothing to undo: %v", err)
	}
	_ = os.MkdirAll(filepath.Join(dir, "full", "x"), 0o755)
	if err := RollbackMigration(ctx, st, &MigrationUndo{Files: []SavedFile{{Path: filepath.Join(dir, "full"), Missing: true}}}); err == nil {
		t.Error("a file that cannot be removed")
	}
	t.Setenv("FAIL", "docker rename")
	if err := RollbackMigration(ctx, st, &MigrationUndo{Renamed: map[string]string{"a": "b"}}); err == nil {
		t.Error("rename failed")
	}
	t.Setenv("FAIL", "docker start")
	if err := RollbackMigration(ctx, st, &MigrationUndo{OldContainers: []string{"a"}}); err == nil {
		t.Error("start failed")
	}
	if stopContainers(ctx, system.Docker, nil) != nil {
		t.Error("nothing to stop")
	}
}

// TestSaveFilesFails checks backups that cannot be made, a file that cannot be looked at or
// read, and a copy that cannot be written ; and a saved file that cannot be removed.
func TestSaveFilesFails(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, map[string]string{"file": "x", "sub/a": "a"})
	if _, err := saveFiles(filepath.Join(dir, "file", "b"), nil, "7.2.0"); err == nil {
		t.Error("backups under a file")
	}
	if _, err := saveFiles(filepath.Join(dir, "b"), []string{filepath.Join(dir, "file", "x")}, "7.2.0"); err == nil {
		t.Error("a path under a file")
	}
	if _, err := saveFiles(filepath.Join(dir, "b"), []string{filepath.Join(dir, "sub")}, "7.2.0"); err == nil {
		t.Error("a folder")
	}
	ro := filepath.Join(dir, "ro")
	_ = os.MkdirAll(ro, 0o500)
	defer os.Chmod(ro, 0o755)
	if _, err := saveFiles(ro, []string{filepath.Join(dir, "file")}, "7.2.0"); err == nil {
		t.Error("a copy that cannot be written")
	}

	newHost(t)
	st, m := runner72(t)
	_ = os.MkdirAll(backupDir(st), 0o700)
	_ = os.Chmod(st.Dir, 0o500)
	defer os.Chmod(st.Dir, 0o755)
	if _, _, _, err := prepareMigration(context.Background(), st, "7.3.0", m); err == nil {
		t.Error("an old file that cannot be removed")
	}
	_ = os.Chmod(st.Dir, 0o755)
	_ = os.RemoveAll(backupDir(st))
	_ = os.WriteFile(backupDir(st), nil, 0o644)
	if _, _, _, err := prepareMigration(context.Background(), st, "7.3.0", m); err == nil {
		t.Error("backups that cannot be made")
	}
}

// TestWaitConnected checks the log's answer, the probe of an outbound Runner whose log cannot
// be read, a container that exited, a context that ends and a time that runs out.
func TestWaitConnected(t *testing.T) {
	newHost(t)
	ctx := context.Background()
	since := time.Now()
	t.Setenv("LOGS", "waiting for an admin to approve")
	if err := waitConnected(ctx, system.Docker, "af_rte", since, 1, false, time.Second); err == nil {
		t.Error("pending")
	}
	t.Setenv("LOGS", "")
	t.Setenv("FAIL", "docker logs")
	ready := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ready.Close()
	port := ready.Listener.Addr().(*net.TCPAddr).Port
	if err := waitConnected(ctx, system.Docker, "af_rte", since, port, false, time.Second); err != nil {
		t.Errorf("ready: %v", err)
	}
	notReady := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer notReady.Close()
	port = notReady.Listener.Addr().(*net.TCPAddr).Port
	if err := waitConnected(ctx, system.Docker, "af_rte", since, port, false, 50*time.Millisecond); err == nil {
		t.Error("never ready")
	}
	t.Setenv("STATUS", "exited")
	if err := waitConnected(ctx, system.Docker, "af_rte", since, 1, true, time.Second); err == nil {
		t.Error("exited")
	}
	t.Setenv("STATUS", "running")
	c, cancel := context.WithCancel(ctx)
	cancel()
	if err := waitConnected(c, system.Docker, "af_rte", since, 1, true, time.Second); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}
