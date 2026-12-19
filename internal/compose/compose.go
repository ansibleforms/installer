package compose

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ansibleforms/installer/internal/health"
	"github.com/ansibleforms/installer/internal/i18n"
	"github.com/ansibleforms/installer/internal/state"
	"github.com/ansibleforms/installer/internal/system"
	"github.com/ansibleforms/installer/internal/ui"
)

// ─── roles ────────────────────────────────────────────────────────────────────

const (
	// RoleController is the whole of AnsibleForms: the app, its database and a local RTE.
	RoleController = "controller"
	// RoleRunner is an RTE alone, running the playbooks of a controller elsewhere.
	RoleRunner = "runner"
	// RoleBuilder is the RTE builder alone, building the RTE images of a controller elsewhere.
	RoleBuilder = "builder"
)

// Options are the answers of a compose installation.
type Options struct {
	// Role is controller, runner or builder.
	Role string
	// Runtime is docker or podman.
	Runtime system.Runtime
	// Dir is the installation folder.
	Dir string
	// Name is the instance's name: its containers' prefix and its compose project. A runner's
	// is also its runner's name under Connections > Runners (RTE_NAME), a builder's its name
	// under Connections > Builders.
	Name string
	// Version is the AnsibleForms version.
	Version string
	// Port is the port on the host: the web interface (controller) or the RTE (runner).
	Port int
	// TLS is how the controller serves: self (a self-signed certificate made here), own (the
	// certificate and key given) or off (HTTP, behind a proxy that does TLS).
	TLS      string
	CertFile string
	KeyFile  string
	// AdminPassword is the controller's first admin password.
	AdminPassword string

	// Runner is what a runner needs: the app, its mode and how it registers. A builder takes
	// the app's address, the join token, the trust of the app's certificate and the token.
	Runner RunnerOptions
	// KeepData leaves the data files the folder has already as they are (a Runner of 7.2
	// moved to the installer's layout keeps its ansible.cfg, roles and collections).
	KeepData bool
}

// RunnerOptions are a runner's answers.
type RunnerOptions struct {
	// AppURL is the app's address (https://forms.example.com).
	AppURL string
	// Mode is outbound (the RTE dials the app) or inbound (the app dials the RTE).
	Mode string
	// JoinToken approves it at once (unattended installs) ; empty: it asks to join and waits for approval.
	JoinToken string
	// Address is where the app reaches an inbound runner (https://10.0.0.5:8000, InboundAddress).
	Address string
	// Host is an inbound runner's host name or IP address, as the app reaches it: the only name
	// of the self-signed certificate its socket is served with.
	Host string
	// TrustAppCert accepts the app's self-signed certificate (APP_TLS_VERIFY=0).
	TrustAppCert bool
	// Token is the runner's own RTE_TOKEN, generated (shown for a registration by hand).
	Token string
	// RteName is its runner's name under Connections > Runners (RTE_NAME) when it is not the
	// instance's name: the runner a 7.2 RTE registered itself as, kept on its upgrade.
	RteName string
}

// Result is what the installation tells at the end.
type Result struct {
	URL           string
	AdminUser     string
	AdminPassword string
	// a runner : its token, whose fingerprint the end shows for its approval
	Token string
	// an inbound runner : the fingerprint of the certificate the app pins (CertFingerprint),
	// shown at the end so the admin compares it in the approval dialog
	CertFingerprint string
}

// ─── compose itself ───────────────────────────────────────────────────────────

// ─── what the tests replace ───────────────────────────────────────────────────

var (
	// geteuid tells the user the installer runs as; the tests pretend to be root or not.
	geteuid = os.Geteuid
	// waitApp waits for the app to answer at its address (health.Wait); the tests answer at
	// once.
	waitApp = health.Wait
	// pollEvery is how often a container's health and its log are looked at again.
	pollEvery = 3 * time.Second
	// Codeload is where the docker repository's archive is downloaded from; the tests (this
	// package's and native's) serve their own.
	Codeload = "https://codeload.github.com/"
	// systemdDir is where root's systemd units go.
	systemdDir = "/etc/systemd/system/"
	// outboundTarget is the address OutboundIP routes to (TEST-NET-3: never reached).
	outboundTarget = "203.0.113.1:9"
)

// composeCmd is the compose command of a runtime, for one project: on Podman, through
// podman-compose when it is installed (system.PreferPodmanCompose).
//
// Args:
//
//	r: the runtime.
//	project: the compose project (the instance's name).
//	args: compose's own arguments (up -d, ps...).
//
// Returns:
//
//	The program and all its arguments.
func composeCmd(r system.Runtime, project string, args ...string) (string, []string) {
	if r == system.Podman {
		// podman-compose when it is there, rather than a provider that needs Podman's socket
		system.PreferPodmanCompose()
	}
	return string(r), append([]string{"compose", "-p", project}, args...)
}

// pullArgs are compose's arguments to pull the images, images it cannot pull left to up.
//
// Args:
//
//	st: the installation.
//
// Returns:
//
//	The arguments.
func pullArgs(st *state.State) []string {
	if st.Runtime == string(system.Docker) {
		return []string{"pull", "--ignore-pull-failures"}
	}
	return []string{"pull"}
}

// pullImages pulls an installation's images before up. An image that is only on this server
// (loaded from a file, a test build named by AF_BUILDER_IMAGE) is not an error: Docker's
// --ignore-pull-failures skips it, and Podman, whose compose has no such flag and fails the
// whole pull, is warned about and let through, as up pulls what is still missing and says so
// if it cannot.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//
// Errors:
//
//	When Docker's pull fails.
func pullImages(ctx context.Context, st *state.State) error {
	err := runCompose(ctx, st, pullArgs(st)...)
	if err != nil && st.Runtime == string(system.Podman) {
		ui.Warn(i18n.T("compose.pullFailed", "error", err))
		return nil
	}
	return err
}

// Project is an installation's compose project: its own when it has one (taken over from an
// installation made by hand), else its instance name, as the installer names it.
//
// Args:
//
//	st: the installation.
//
// Returns:
//
//	The compose project.
func Project(st *state.State) string {
	if st.Project != "" {
		return st.Project
	}
	return st.Name
}

// runCompose runs compose in the installation folder, its output shown.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//	args: compose's arguments.
//
// Errors:
//
//	When compose fails.
func runCompose(ctx context.Context, st *state.State, args ...string) error {
	if err := readyPodman(ctx, system.Runtime(st.Runtime)); err != nil {
		return err
	}
	name, all := composeCmd(system.Runtime(st.Runtime), Project(st), args...)
	return system.Run(ctx, st.Dir, name, all...)
}

// ─── install ──────────────────────────────────────────────────────────────────

// Install installs AnsibleForms with compose: the files, the secrets, the certificate, the
// containers, then waits for it to answer.
//
// Args:
//
//	ctx: the context, to cancel.
//	o: the answers.
//
// Returns:
//
//	The installation's state (saved) and what to tell at the end.
//
// Errors:
//
//	When a step fails; the folder is left for a look.
func Install(ctx context.Context, o Options) (*state.State, *Result, error) {
	if err := CheckFolder(o.Dir); err != nil {
		return nil, nil, err
	}
	// compose on Podman settled before anything is written
	if err := readyPodman(ctx, o.Runtime); err != nil {
		return nil, nil, err
	}
	if err := checkContainers(ctx, o.Runtime, o.Name, o.Role); err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(o.Dir, 0o755); err != nil {
		return nil, nil, err
	}
	st := &state.State{
		Mode: state.Compose, Role: o.Role, Version: o.Version, Runtime: string(o.Runtime),
		Dir: o.Dir, Name: o.Name, Port: o.Port, HTTPS: o.TLS != "off",
		InstalledAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	var res *Result
	var err error
	switch o.Role {
	case RoleRunner:
		res, err = writeRunner(ctx, o, nil)
	case RoleBuilder:
		res, err = writeBuilder(o)
	default:
		res, err = writeController(ctx, o)
	}
	if err != nil {
		return nil, nil, err
	}
	// a builder has no data folder : its work is on a volume of its own
	if o.Role != RoleBuilder {
		if err := ownData(ctx, o.Runtime, filepath.Join(o.Dir, "data")); err != nil {
			return nil, nil, err
		}
	}

	ui.Step(i18n.T("compose.pulling"))
	// an image that is only on this server (loaded from a file, a mirror) is not an error : up
	// pulls what is still missing and says so if it cannot
	if err := pullImages(ctx, st); err != nil {
		return nil, nil, err
	}
	ui.Step(i18n.T("compose.starting"))
	if err := runCompose(ctx, st, "up", "-d"); err != nil {
		return nil, nil, err
	}
	if err := st.Save(); err != nil {
		return nil, nil, err
	}
	if o.Runtime == system.Podman {
		if err := writeSystemd(ctx, st); err != nil {
			ui.Warn(i18n.T("compose.systemdFailed", "error", err))
		}
	}
	if o.Role == RoleController {
		ui.Step(i18n.T("compose.waiting"))
		if _, err := waitApp(ctx, res.URL, 10*time.Minute); err != nil {
			return st, res, err
		}
	} else {
		ui.Step(i18n.T(map[bool]string{true: "compose.waitingBuilder", false: "compose.waitingRunner"}[o.Role == RoleBuilder]))
		if err := waitHealthy(ctx, st, agentContainer(st.Name, o.Role), 5*time.Minute); err != nil {
			return st, res, err
		}
	}
	return st, res, nil
}

// CheckFolder refuses a folder that already holds something (another installation, files of
// the person's own).
//
// Args:
//
//	dir: the installation folder.
//
// Errors:
//
//	When it exists and is not empty.
func CheckFolder(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return errors.New(i18n.T("compose.folderNotEmpty", "dir", dir))
	}
	return nil
}

// checkContainers refuses an instance name whose containers exist already (an older
// installation, another instance).
//
// Args:
//
//	ctx: the context, to cancel.
//	r: the runtime.
//	name: the instance's name.
//	role: what is installed (a runner has only its RTE, a builder only its builder).
//
// Errors:
//
//	When one of its containers exists.
func checkContainers(ctx context.Context, r system.Runtime, name, role string) error {
	wanted := []string{name + "_db", name + "_app", name + "_rte"}
	switch role {
	case RoleRunner:
		wanted = []string{name + "_rte"}
	case RoleBuilder:
		wanted = []string{name}
	}
	out, err := system.Output(ctx, "", string(r), "ps", "-a", "--format", "{{.Names}}")
	if err != nil {
		return nil // the runtime answers later, or says why itself
	}
	have := map[string]bool{}
	for _, n := range strings.Fields(out) {
		have[n] = true
	}
	for _, w := range wanted {
		if have[w] {
			return errors.New(i18n.T("compose.containerExists", "container", w))
		}
	}
	return nil
}

// writeController writes a controller's files: the docker repository's, the compose file
// pinned to the version, the .env with secrets of its own, and the certificate.
//
// Args:
//
//	ctx: the context, to cancel.
//	o: the answers.
//
// Returns:
//
//	Where it will answer and how to sign in.
//
// Errors:
//
//	When a file cannot be fetched or written.
func writeController(ctx context.Context, o Options) (*Result, error) {
	ui.Step(i18n.T("compose.fetching"))
	ref, _, err := Fetch(ctx, o.Version, o.Dir, nil, false)
	if err != nil {
		return nil, err
	}
	if ref == "main" {
		ui.Warn(i18n.T("compose.fromMain", "version", o.Version))
	}
	if err := pinCompose(o.Dir, o.Version, o.Name); err != nil {
		return nil, err
	}

	ui.Step(i18n.T("compose.secrets"))
	envPath := filepath.Join(o.Dir, ".env")
	env, err := os.ReadFile(envPath)
	if err != nil {
		return nil, err
	}
	scheme, https := "https", "1"
	if o.TLS == "off" {
		scheme, https = "http", "0"
	}
	admin := o.AdminPassword
	if admin == "" {
		admin = Secret(16)
	}
	values := map[string]string{
		"MYSQLDB_ROOT_PASSWORD": Secret(24),
		"MYSQLDB_PASSWORD":      Secret(24),
		// MySQL on this server only : the runners talk to the app, never to its database
		"MYSQLDB_LOCAL_PORT": fmt.Sprintf("127.0.0.1:%d", FreePort("127.0.0.1", 3306)),
		"WEBAPP_LOCAL_PORT":  strconv.Itoa(o.Port),
		"WEBAPP_DOCKER_PORT": portInside(o.TLS),
		"HTTPS":              https,
		"ADMIN_PASSWORD":     admin,
		"RTE_TOKEN":          Secret(32),
		// the key stored credentials are encrypted with : exactly 32 characters (aes-256)
		"ENCRYPTION_SECRET":   Secret(32),
		"ACCESS_TOKEN_SECRET": Secret(48),
	}
	if err := os.WriteFile(envPath, []byte(SetEnv(string(env), values)), 0o600); err != nil {
		return nil, err
	}

	switch o.TLS {
	case "self":
		ui.Step(i18n.T("compose.selfSigned"))
		if err := SelfSigned(filepath.Join(o.Dir, "data/certificates/cert.pem"), filepath.Join(o.Dir, "data/certificates/key.pem")); err != nil {
			return nil, err
		}
	case "own":
		if err := CopyFile(o.CertFile, filepath.Join(o.Dir, "data/certificates/cert.pem"), 0o644); err != nil {
			return nil, err
		}
		if err := CopyFile(o.KeyFile, filepath.Join(o.Dir, "data/certificates/key.pem"), 0o600); err != nil {
			return nil, err
		}
	}
	if err := prepareEngine(ctx, o.Runtime, o.Dir); err != nil {
		return nil, err
	}
	return &Result{
		URL:           fmt.Sprintf("%s://localhost:%d", scheme, o.Port),
		AdminUser:     orDefault(GetEnv(string(env), "ADMIN_USERNAME"), "admin"),
		AdminPassword: admin,
	}, nil
}

// portInside is the port the app listens on in its container: 443 with TLS, 8000 without,
// as the image's defaults.
//
// Args:
//
//	tls: self, own or off.
//
// Returns:
//
//	The port, as text for the .env.
func portInside(tls string) string {
	if tls == "off" {
		return "8000"
	}
	return "443"
}

// pinCompose rewrites the compose file for the version and the instance (PrepareCompose).
//
// Args:
//
//	dir: the installation folder.
//	version: the AnsibleForms version.
//	name: the instance's name.
//
// Errors:
//
//	When the file cannot be read or written.
func pinCompose(dir, version, name string) error {
	p := filepath.Join(dir, "docker-compose.yml")
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	return os.WriteFile(p, []byte(PrepareCompose(string(data), version, name)), 0o644)
}

// runnerCompose is a runner's compose file: the RTE Runner alone, talking to the app over one
// WebSocket (RTE_MODE in .env), with no database credentials, starting each job in a container
// of its own through the engine's socket (engine.go). An inbound runner serves HTTPS (HTTPS=1 in
// .env) with ./data/certificates.
const runnerCompose = `# AnsibleForms RTE Runner, written by the AnsibleForms installer.
# It runs the playbooks of the app at APP_URL (see .env) over one WebSocket : it dials the app
# (RTE_MODE=outbound) or the app dials it (RTE_MODE=inbound). It holds no database credentials.
# It starts each job in a container of its own from RTE_IMAGE, through the engine's socket
# (ENGINE_SOCKET in .env), which gives it that engine's full rights on this server. The job's
# files come from the app with each job ; ./data keeps what is not acked yet (rte-spool), the
# files received (rte-files), and the ansible.cfg, roles, collections, SSH key, python
# libraries, vars files and uploads every job gets (RTE_JOB_MOUNTS).
# Inbound, it serves HTTPS (HTTPS=1 in .env) with the certificate in ./data/certificates.
services:
  rte:
    image: {{IMAGE}}
    container_name: {{NAME}}_rte
    # a fixed host name : the runner labels its jobs' containers with it, so after a recreate
    # (an upgrade, a changed setting) it finds the jobs it was running ; without one it would
    # take the new container's id and lose them
    hostname: {{NAME}}-rte
    restart: unless-stopped
    user: "${RTE_USER:-1000}"
    group_add:
      - "${ENGINE_SOCKET_GID:-0}"
    ports:
      - ${RTE_LOCAL_PORT}:8000
    env_file:
      - ./.env
    environment:
      - PORT=8000
      - HTTPS=${HTTPS:-0}
      - RTE_ENGINE_SOCKET=/run/engine.sock
      - RTE_IMAGE={{JOB_IMAGE}}
      - RTE_JOB_MOUNTS=` + jobMounts + `
      - PYTHONPATH=/app/dist/persistent/python/lib
    healthcheck:
      test: ["CMD", "ansibleforms-rte-runner", "health"]
      interval: 10s
      timeout: 5s
      retries: 30
      start_period: 30s
    volumes:
      - ./data:/app/dist/persistent
      - ${ENGINE_SOCKET:-/var/run/docker.sock}:/run/engine.sock
`

// jobMounts is what every job gets from ./data, as the playbooks had it in the RTE's own
// container before 7.9.0 : the ansible.cfg, the roles and collections (writable : the Galaxy
// install playbook adds to them), the SSH key and the git settings, the libraries the pip
// install playbook adds, and the vars files and uploads (read-only, at their paths in the app).
const jobMounts = "/app/dist/persistent/ansible/ansible.cfg:/etc/ansible/ansible.cfg," +
	"/app/dist/persistent/ansible/roles:/etc/ansible/roles:rw," +
	"/app/dist/persistent/ansible/collections:/etc/ansible/collections:rw," +
	"/app/dist/persistent/ssh:/home/node/.ssh:rw," +
	"/app/dist/persistent/git/.gitconfig:/home/node/.gitconfig," +
	"/app/dist/persistent/python:/app/dist/persistent/python:rw," +
	"/app/dist/persistent/vars:/app/dist/persistent/vars," +
	"/app/dist/persistent/uploads:/app/dist/persistent/uploads"

// runnerComposeFor is a runner's compose file for a version and an instance.
//
// Args:
//
//	version: the AnsibleForms version.
//	name: the instance's name.
//
// Returns:
//
//	The compose file.
func runnerComposeFor(version, name string) string {
	return strings.NewReplacer("{{IMAGE}}", RunnerImage(version), "{{JOB_IMAGE}}", RteImage(version), "{{NAME}}", name).Replace(runnerCompose)
}

// runnerData are the docker repository's folders a runner keeps: the ansible configuration,
// roles and collections, and the SSH and git settings (its playbooks come from the app).
var runnerData = []string{"data", "data/ansible", "data/ssh", "data/git"}

// writeRunner writes a runner's files: the docker repository's ansible folders, its compose
// file, and its .env with the app's address, its mode and a token of its own.
//
// Args:
//
//	ctx: the context, to cancel.
//	o: the answers.
//	carry: the settings of a Runner of 7.2 carried into its .env (carriedEnv) ; nil : none.
//
// Returns:
//
//	Its token and, inbound, the address the app reaches it on.
//
// Errors:
//
//	When a file cannot be fetched or written.
func writeRunner(ctx context.Context, o Options, carry map[string]string) (*Result, error) {
	ui.Step(i18n.T("compose.fetching"))
	only := func(rel string) bool {
		for _, p := range runnerData {
			if rel == p || strings.HasPrefix(rel, p+"/") {
				return true
			}
		}
		return false
	}
	if _, _, err := Fetch(ctx, o.Version, o.Dir, only, o.KeepData); err != nil {
		return nil, err
	}
	content := runnerComposeFor(o.Version, o.Name)
	r := o.Runner
	token := r.Token
	if token == "" {
		token = Secret(32)
	}
	// outbound : nothing reaches it from outside, its probes on this server only
	bind := fmt.Sprintf("127.0.0.1:%d", o.Port)
	if r.Mode == "inbound" {
		bind = strconv.Itoa(o.Port)
	}
	lines := []string{
		"# AnsibleForms RTE runner, written by the AnsibleForms installer",
		"# outbound : it dials the app ; inbound : the app dials it at RTE_URL",
		"RTE_MODE=" + r.Mode,
		"# the app's address",
		"APP_URL=" + r.AppURL,
		"# its runner's name under Connections > Runners",
		"RTE_NAME=" + orDefault(r.RteName, o.Name),
		"# the token the app and this RTE share (its runner's RTE credential holds the same)",
		"RTE_TOKEN=" + token,
		"RTE_LOCAL_PORT=" + bind,
	}
	if r.JoinToken != "" {
		lines = append(lines, "# the join token that approves it at once, presented once", "RTE_JOIN_TOKEN="+r.JoinToken)
	}
	res := &Result{URL: r.Address, Token: token}
	if r.Mode == "inbound" {
		// its socket over TLS : a certificate of its own address, which the app pins when it
		// asks to join (data/certificates is where the image reads it, HTTPS_CERT and HTTPS_KEY
		// left to their defaults)
		ui.Step(i18n.T("compose.selfSigned"))
		fp, err := RunnerCertificate(filepath.Join(o.Dir, "data/certificates/cert.pem"), filepath.Join(o.Dir, "data/certificates/key.pem"), r.Host)
		if err != nil {
			return nil, err
		}
		res.CertFingerprint = fp
		lines = append(lines,
			"# where the app reaches it",
			"RTE_URL="+r.Address,
			"# its socket over TLS, with the self-signed certificate in data/certificates that the app pins",
			"HTTPS=1")
	}
	if r.TrustAppCert {
		lines = append(lines, "# the app's certificate is self-signed : accepted as it is", "APP_TLS_VERIFY=0")
	}
	// its compose file and its settings, the settings readable by their owner only
	for _, f := range []struct {
		name, content string
		mode          os.FileMode
	}{{"docker-compose.yml", content, 0o644}, {".env", carriedEnv(strings.Join(lines, "\n")+"\n", carry), 0o600}} {
		p := filepath.Join(o.Dir, f.name)
		if err := os.WriteFile(p, []byte(f.content), f.mode); err != nil {
			return nil, err
		}
		// a file that was there keeps its mode through WriteFile: set it (the file is the
		// installer's own, just written)
		_ = os.Chmod(p, f.mode)
	}
	if err := prepareEngine(ctx, o.Runtime, o.Dir); err != nil {
		return nil, err
	}
	return res, nil
}

// InboundAddress is where the app reaches an inbound runner: always HTTPS, as the runner
// serves its socket with a pinned self-signed certificate.
//
// Args:
//
//	host: the runner's host name or IP address (an IPv6 address bracketed or not).
//	port: its port on the host.
//
// Returns:
//
//	Its address (https://10.0.0.5:8000, https://[2001:db8::5]:8000).
func InboundAddress(host string, port int) string {
	return "https://" + net.JoinHostPort(strings.Trim(strings.TrimSpace(host), "[]"), strconv.Itoa(port))
}

// orDefault gives a value, or a default for an empty one.
//
// Args:
//
//	v: the value.
//	def: the default.
//
// Returns:
//
//	v, or def when v is empty.
func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// ownData gives the data folder to the containers' user (uid 1000), as the docker
// repository's README asks: directly as root, through podman unshare rootless, through a
// short container for a docker group member.
//
// Args:
//
//	ctx: the context, to cancel.
//	r: the runtime.
//	dir: the data folder.
//
// Errors:
//
//	When it cannot be changed.
func ownData(ctx context.Context, r system.Runtime, dir string) error {
	return own(ctx, r, dir, true, nil)
}

// ownAdded gives the files an upgrade added to the data folder, and the folders it made for
// them, to the containers' user (uid 1000), and nothing else: the rest of the folder keeps
// its owners, MySQL's own files (data/mysql/db, its user's) above all, which a running MySQL
// could no longer write, nor delete on a restore, once given to another user.
//
// Args:
//
//	ctx: the context, to cancel.
//	r: the runtime.
//	dir: the data folder.
//	added: the files added, by their path in the docker repository (data/python/.gitkeep).
//
// Errors:
//
//	When they cannot be changed.
func ownAdded(ctx context.Context, r system.Runtime, dir string, added []string) error {
	seen := map[string]bool{}
	var rels []string
	for _, a := range added {
		// the file, then each folder above it up to the data folder itself (not included)
		for rel := strings.TrimPrefix(a, "data/"); rel != "." && rel != "" && !seen[rel]; rel = path.Dir(rel) {
			seen[rel] = true
			rels = append(rels, rel)
		}
	}
	if len(rels) == 0 {
		return nil
	}
	sort.Strings(rels)
	return own(ctx, r, dir, false, rels)
}

// own gives the data folder, or some of its paths, to the containers' user (uid 1000):
// directly as root, through podman unshare rootless, through a short container for a docker
// group member, and not at all as uid 1000 itself.
//
// Args:
//
//	ctx: the context, to cancel.
//	r: the runtime.
//	dir: the data folder.
//	recursive: everything below the paths too (chown -R).
//	rels: the paths, relative to the data folder (slash separated); none is the folder itself.
//
// Errors:
//
//	When they cannot be changed.
func own(ctx context.Context, r system.Runtime, dir string, recursive bool, rels []string) error {
	if geteuid() == 1000 && r != system.Podman {
		return nil
	}
	args := []string{"1000:1000"}
	if recursive {
		args = []string{"-R", "1000:1000"}
	}
	// the paths as this host sees them, or as the short container mounts the folder (/d)
	paths := func(base string, join func(string, string) string) []string {
		if len(rels) == 0 {
			return []string{base}
		}
		out := make([]string, len(rels))
		for i, rel := range rels {
			out[i] = join(base, rel)
		}
		return out
	}
	host := func(base, rel string) string { return filepath.Join(base, filepath.FromSlash(rel)) }
	inside := func(base, rel string) string { return path.Join(base, rel) }
	switch {
	case geteuid() == 0:
		return system.Run(ctx, "", "chown", append(args, paths(dir, host)...)...)
	case r == system.Podman:
		return system.Run(ctx, "", "podman", append(append([]string{"unshare", "chown"}, args...), paths(dir, host)...)...)
	}
	return system.Run(ctx, "", "docker", append(append([]string{"run", "--rm", "-v", dir + ":/d", "busybox", "chown"}, args...), paths("/d", inside)...)...)
}

// waitHealthy waits for a container's health check to pass (a runner: nothing answers on
// the host without its token).
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//	container: the container.
//	timeout: how long to wait.
//
// Errors:
//
//	When it is not healthy in time.
func waitHealthy(ctx context.Context, st *state.State, container string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		out, _ := system.Output(ctx, "", st.Runtime, "inspect", "--format", "{{.State.Health.Status}}", container)
		if out == "healthy" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery):
		}
	}
	return errors.New(i18n.T("compose.notHealthy", "container", container))
}
