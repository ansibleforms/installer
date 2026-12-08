package native

// ─── the RTE builder ──────────────────────────────────────────────────────────
//
// A Builder installed directly on the server: the builder's static binary from its GitHub
// release, BuildKit from moby/buildkit's, and two systemd services. BuildKit runs as root (a
// rootful buildkitd, its OCI worker), and serves its socket to the builder's group only ; the
// builder runs as its system user and builds through that socket (BUILDKIT_HOST), starting no
// buildkitd of its own.
//
// The layout of its installation folder (/opt/ansibleforms-builder):
//
//	releases/<version>/      the builder's binary, and a link to the BuildKit it runs with
//	current                  the link to the release that runs (an upgrade moves it, a rollback too)
//	runtime/buildkit-<v>/    BuildKit's binaries: buildkitd, buildkit-runc, its QEMU emulators
//	data/                    the builder's work (BUILDER_WORK_PATH): its spool, its builds' files
//	buildkit/                buildkitd's state and cache, root's
//	home/                    the system user's home
//	builder.env              the builder's settings and its token

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ansibleforms/installer/internal/compose"
	"github.com/ansibleforms/installer/internal/i18n"
	"github.com/ansibleforms/installer/internal/state"
	"github.com/ansibleforms/installer/internal/system"
	"github.com/ansibleforms/installer/internal/ui"
)

// BuilderRepo is the builder's GitHub repository, whose releases carry its static binaries
// (ansibleforms-rte-builder_linux_<arch>) and their SHA256SUMS.
const BuilderRepo = "ansibleforms/builder"

// BuildkitVersion is the BuildKit release a native Builder runs, from moby/buildkit's GitHub
// releases. Dependabot does not see a version in Go code: it is bumped by hand, with the
// SHA-256 of both archives in buildkitSums, and best together with the moby/buildkit image the
// builder's own Dockerfile pins. The sums are GitHub's digests of the release's assets:
//
//	gh api repos/moby/buildkit/releases/tags/<version> \
//	  --jq '.assets[] | select(.name | test("linux-(amd|arm)64.tar.gz$")) | "\(.digest) \(.name)"'
//
// An upgrade moves an installation's BuildKit to the one this installer pins.
const BuildkitVersion = "v0.35.1"

// buildkitSums are the SHA-256 of BuildKit's archive for each architecture, at BuildkitVersion
// (moby/buildkit publishes no checksum files: these are pinned here, the archive checked
// against them) ; the tests pin their own.
var buildkitSums = map[string]string{
	"amd64": "b248c2b91698aafef11818fe8b681dc5e341581f7d5676709ff45ca1f29b0408",
	"arm64": "46c7d1799250bd8b31266ed718715ab9d3464bad0455d5bfbe48e2eeb92ca965",
}

// buildkitUnit is the systemd service of BuildKit: one per server, as its socket is.
const buildkitUnit = "ansibleforms-buildkitd"

// buildkitSocket is where BuildKit listens, for the builder's group only.
const buildkitSocket = "/run/buildkit/buildkitd.sock"

// builderBinary is the builder's program in a release's folder.
const builderBinary = "ansibleforms-rte-builder"

// builderPackages are what a Builder needs of the distribution: the certificates it checks
// the controller's and the registries' with.
var builderPackages = system.Packages{
	Apt:    []string{"ca-certificates"},
	Dnf:    []string{"ca-certificates"},
	Zypper: []string{"ca-certificates"},
}

// buildkitState is buildkitd's own folder: its state and its cache, root's.
func (l layout) buildkitState() string { return filepath.Join(l.dir, "buildkit") }

// ─── install ──────────────────────────────────────────────────────────────────

// installBuilder installs a Builder: the packages, the system user, the release (the
// builder's binary and BuildKit), its settings and both services, then waits for its probes.
//
// Args:
//
//	ctx: the context, to cancel.
//	l: the installation.
//	o: the answers (o.Runner holds the controller, the join token and the token ; o.Port the
//	   port of its probes, a free one when 0).
//
// Returns:
//
//	The installation's state (saved) and its token, whose fingerprint the end shows.
//
// Errors:
//
//	When a step fails; what was made is left for a look.
func installBuilder(ctx context.Context, l layout, o compose.Options) (*state.State, *compose.Result, error) {
	// step 1 : the packages and the system user, whose group reaches BuildKit's socket
	ui.Step(i18n.T("native.prereqs"))
	if err := system.InstallPackages(ctx, builderPackages); err != nil {
		return nil, nil, err
	}
	ui.Step(i18n.T("native.user", "user", o.Name))
	if err := os.MkdirAll(o.Dir, 0o755); err != nil {
		return nil, nil, err
	}
	if err := ensureUser(ctx, l); err != nil {
		return nil, nil, err
	}

	// step 2 : the release, then its settings
	if err := prepareBuilder(ctx, l, o.Version); err != nil {
		return nil, nil, err
	}
	if err := switchTo(l, o.Version); err != nil {
		return nil, nil, err
	}
	port := o.Port
	if port == 0 {
		port = compose.FreePort("127.0.0.1", 8000)
	}
	res, err := writeBuilderEnv(l, o, port)
	if err != nil {
		return nil, nil, err
	}
	if err := own(ctx, l); err != nil {
		return nil, nil, err
	}

	// step 3 : BuildKit's service and the builder's, BuildKit started first
	ui.Step(i18n.T("native.services"))
	if err := writeBuilderUnits(l); err != nil {
		return nil, nil, err
	}
	if err := system.Run(ctx, "", "systemctl", "daemon-reload"); err != nil {
		return nil, nil, err
	}
	for _, s := range services(compose.RoleBuilder) {
		if err := system.Run(ctx, "", "systemctl", "enable", "--now", l.unit(s)); err != nil {
			return nil, nil, err
		}
	}
	st := &state.State{
		Mode: state.Native, Role: compose.RoleBuilder, Version: o.Version, Dir: o.Dir, Name: o.Name, Port: port,
		InstalledAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := st.Save(); err != nil {
		return nil, nil, err
	}
	ui.Step(i18n.T("compose.waitingBuilder"))
	if err := waitPort(ctx, l.unit("builder"), port, 3*time.Minute); err != nil {
		return st, res, err
	}
	return st, res, nil
}

// writeBuilderEnv writes a Builder's settings: the controller's address, its name and a token
// of its own (the join token too, when one was given), its work folder and this server's
// BuildKit ; and makes its work folder and BuildKit's.
//
// Args:
//
//	l: the installation.
//	o: the answers.
//	port: the port of its probes, on this machine only.
//
// Returns:
//
//	Its token.
//
// Errors:
//
//	When a folder or the file cannot be made.
func writeBuilderEnv(l layout, o compose.Options, port int) (*compose.Result, error) {
	r := o.Runner
	token := r.Token
	if token == "" {
		token = compose.Secret(32)
	}
	name := r.RteName
	if name == "" {
		name = o.Name
	}
	lines := []string{
		"# the controller it dials : its address as people open it",
		"CONTROLLER_URL=" + r.AppURL,
		"# its name under Connections > Builders",
		"RTE_NAME=" + name,
		"# its own token : the controller keeps it for it once it joins",
		"RTE_TOKEN=" + token,
	}
	if r.JoinToken != "" {
		lines = append(lines, "# the join token that approves it at once, presented once", "RTE_JOIN_TOKEN="+r.JoinToken)
	}
	if r.TrustAppCert {
		lines = append(lines, "# the controller's certificate is self-signed : accepted as it is", "CONTROLLER_TLS_VERIFY=0")
	}
	lines = append(lines,
		"# its spool and its builds' files",
		"BUILDER_WORK_PATH="+l.data(),
		"# the BuildKit of this server (the "+buildkitUnit+" service) : it starts none of its own",
		"BUILDKIT_HOST=unix://"+buildkitSocket,
		"# its probes answer on this machine only",
		fmt.Sprintf("PORT=%d", port),
		"LISTEN_HOST=127.0.0.1",
		"HOME="+l.home(),
		"# how many builds it runs at once (1 by default) : more on a host with the CPU, memory and disk",
		"# BUILDER_MAX_JOBS=1",
	)
	if err := os.MkdirAll(l.data(), 0o750); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(l.buildkitState(), 0o700); err != nil {
		return nil, err
	}
	if err := writeEnv(l, "builder", "AnsibleForms RTE builder, written by the AnsibleForms installer", lines); err != nil {
		return nil, err
	}
	return &compose.Result{Token: token}, nil
}

// ─── the release ──────────────────────────────────────────────────────────────

// builderAsset is the name of the builder's binary for this server's architecture.
func builderAsset() string {
	return "ansibleforms-rte-builder_linux_" + system.Arch()
}

// builderBase is where a builder release's files are published.
func builderBase(version string) string {
	return fmt.Sprintf("%s/%s/releases/download/%s", githubBase, BuilderRepo, version)
}

// buildkitURL is BuildKit's archive for this server's architecture, at BuildkitVersion.
func buildkitURL() string {
	return fmt.Sprintf("%s/moby/buildkit/releases/download/%s/buildkit-%s.linux-%s.tar.gz", githubBase, BuildkitVersion, BuildkitVersion, system.Arch())
}

// prepareBuilder puts a Builder's release in place, next to the one that runs: the builder's
// binary, its checksum checked against the release's SHA256SUMS, and a link to the BuildKit
// this installer pins. A release that is already there (a retried upgrade) is used as it is.
//
// Args:
//
//	ctx: the context, to cancel.
//	l: the installation.
//	version: the builder's version (AnsibleForms').
//
// Errors:
//
//	When a download, a checksum or a file fails ; a release without binaries is said so.
func prepareBuilder(ctx context.Context, l layout, version string) error {
	dir := l.release(version)
	if _, err := os.Stat(filepath.Join(dir, ".complete")); err == nil {
		return nil
	}
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	ui.Step(i18n.T("native.builder", "version", version))
	if err := fetchBinary(ctx, builderBase(version), builderAsset(), filepath.Join(dir, builderBinary)); err != nil {
		if errors.Is(err, errNotFound) {
			return errors.New(i18n.T("native.noBuilder", "version", version))
		}
		return err
	}
	bk, err := installBuildkit(ctx, l)
	if err != nil {
		return err
	}
	if err := os.Symlink(bk, filepath.Join(dir, "buildkit")); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, ".complete"), []byte(version+"\n"), 0o644)
}

// installBuildkit installs BuildKit at BuildkitVersion into the runtimes, its archive checked
// against the SHA-256 pinned for this architecture ; one already there is used as it is.
//
// Args:
//
//	ctx: the context, to cancel.
//	l: the installation.
//
// Returns:
//
//	Its folder (buildkitd, buildkit-runc and the rest of the archive's bin/).
//
// Errors:
//
//	When no sum is pinned for the architecture, or the download or the checksum fails.
func installBuildkit(ctx context.Context, l layout) (string, error) {
	dir := filepath.Join(l.runtime(), "buildkit-"+BuildkitVersion)
	if _, err := os.Stat(filepath.Join(dir, "buildkitd")); err == nil {
		return dir, nil
	}
	sum := buildkitSums[system.Arch()]
	if sum == "" {
		return "", fmt.Errorf("no BuildKit checksum for %s", system.Arch())
	}
	ui.Step(i18n.T("native.buildkit", "version", strings.TrimPrefix(BuildkitVersion, "v")))
	tmp := dir + ".tmp"
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return "", err
	}
	// the archive holds bin/ alone : its programs go straight into the folder
	if err := fetchSum(ctx, buildkitURL(), sum, tmp, 1); err != nil {
		return "", err
	}
	return dir, os.Rename(tmp, dir)
}

// fetchBinary downloads a program whose SHA-256 a SHA256SUMS file next to it lists, checks it
// and puts it in place, executable.
//
// Args:
//
//	ctx: the context, to cancel.
//	base: the folder both are published in.
//	name: the program's name there.
//	dest: where it goes.
//
// Errors:
//
//	errNotFound when the release has no SHA256SUMS ; else when it lists no such program, the
//	download fails, the checksum differs or the file cannot be written.
func fetchBinary(ctx context.Context, base, name, dest string) error {
	sums, err := getText(ctx, base+"/SHA256SUMS")
	if err != nil {
		return err
	}
	sum := ""
	for _, line := range strings.Split(sums, "\n") {
		// "<sum>  <name>", or "<sum> *<name>" from a binary-mode sha256sum
		if f := strings.Fields(line); len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			sum = f[0]
		}
	}
	if sum == "" {
		return fmt.Errorf("%s/SHA256SUMS lists no %s", base, name)
	}
	body, err := get(ctx, base+"/"+name)
	if err != nil {
		return err
	}
	defer body.Close()
	tmp := dest + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), body)
	// the copy's error first, else the close's (a write the disk refused late)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("downloading %s/%s: %w", base, name, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, sum) {
		return fmt.Errorf("the checksum of %s/%s is %s, not %s", base, name, got, sum)
	}
	return os.Rename(tmp, dest)
}

// pruneBuildkit deletes the BuildKits no release left links to (after prune).
//
// Args:
//
//	l: the installation.
func pruneBuildkit(l layout) {
	used := map[string]bool{}
	releases, _ := os.ReadDir(l.releases())
	for _, r := range releases {
		if target, err := os.Readlink(filepath.Join(l.releases(), r.Name(), "buildkit")); err == nil {
			used[filepath.Base(target)] = true
		}
	}
	runtimes, _ := os.ReadDir(l.runtime())
	for _, e := range runtimes {
		if strings.HasPrefix(e.Name(), "buildkit-") && !used[e.Name()] {
			_ = os.RemoveAll(filepath.Join(l.runtime(), e.Name()))
		}
	}
}

// ─── the services ─────────────────────────────────────────────────────────────

// builderUnitTemplate is the builder's systemd unit: its system user, its settings, its
// binary of the current release ; BuildKit's service is required and started before it.
const builderUnitTemplate = `# AnsibleForms RTE builder ({{NAME}}), written by the AnsibleForms installer
[Unit]
Description=AnsibleForms RTE builder ({{NAME}})
After=network-online.target {{BUILDKIT}}.service
Wants=network-online.target
Requires={{BUILDKIT}}.service

[Service]
Type=simple
User={{NAME}}
Group={{NAME}}
WorkingDirectory={{DIR}}
EnvironmentFile={{DIR}}/builder.env
ExecStart={{DIR}}/current/` + builderBinary + `
Restart=on-failure
RestartSec=5
PrivateTmp=true
ProtectSystem=full
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
`

// buildkitUnitTemplate is BuildKit's systemd unit: buildkitd of the current release, as root,
// its OCI worker running the builds with the archive's runc (buildkit-runc, found on its PATH
// with the QEMU emulators that build for the other architecture), its socket owned by the
// builder's group, its state in the installation's folder. It tells systemd once it listens
// (Type=notify), so the builder starts on a socket that answers ; Delegate lets it make the
// builds' cgroups.
const buildkitUnitTemplate = `# BuildKit of the AnsibleForms RTE builder ({{NAME}}), written by the AnsibleForms installer.
# It runs as root ; its socket is for the group {{NAME}} only, the builder's system user.
[Unit]
Description=BuildKit of the AnsibleForms RTE builder ({{NAME}})
After=network-online.target
Wants=network-online.target

[Service]
Type=notify
Environment=PATH={{DIR}}/current/buildkit:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
ExecStart={{DIR}}/current/buildkit/buildkitd --addr unix://{{SOCKET}} --group {{NAME}} --root {{DIR}}/buildkit --oci-worker=true --containerd-worker=false
Restart=on-failure
RestartSec=5
Delegate=yes
KillMode=mixed
LimitNOFILE=1048576
TasksMax=infinity

[Install]
WantedBy=multi-user.target
`

// writeBuilderUnits writes BuildKit's unit and the builder's.
//
// Args:
//
//	l: the installation.
//
// Errors:
//
//	When a file cannot be written.
func writeBuilderUnits(l layout) error {
	r := strings.NewReplacer("{{NAME}}", l.name, "{{DIR}}", l.dir, "{{BUILDKIT}}", buildkitUnit, "{{SOCKET}}", buildkitSocket)
	for service, template := range map[string]string{"buildkitd": buildkitUnitTemplate, "builder": builderUnitTemplate} {
		if err := os.WriteFile(l.unitPath(service), []byte(r.Replace(template)), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// ─── upgrade ──────────────────────────────────────────────────────────────────

// upgradeBuilder moves a Builder to another version: its release put in place while the old
// one runs (the builder's binary of that version, BuildKit at this installer's version), its
// units written again, both services stopped, the current link moved, both started, and the
// builder's probes waited for.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation (saved with the new version once it answers).
//	to: the version to upgrade to.
//
// Returns:
//
//	What Rollback needs: the version before (a Builder has no database).
//
// Errors:
//
//	When a step fails.
func upgradeBuilder(ctx context.Context, st *state.State, to string) (*Undo, error) {
	l := layout{dir: st.Dir, name: st.Name}
	undo := &Undo{Version: st.Version}
	if err := prepareBuilder(ctx, l, to); err != nil {
		return nil, err
	}
	if err := own(ctx, l); err != nil {
		return nil, err
	}
	ui.Step(i18n.T("native.services"))
	if err := writeBuilderUnits(l); err != nil {
		return nil, err
	}
	if err := system.Run(ctx, "", "systemctl", "daemon-reload"); err != nil {
		return nil, err
	}
	if err := systemctl(ctx, l, st.Role, "stop"); err != nil {
		return undo, err
	}
	if err := switchTo(l, to); err != nil {
		return undo, err
	}
	if err := systemctl(ctx, l, st.Role, "start"); err != nil {
		return undo, err
	}
	ui.Step(i18n.T("compose.waitingBuilder"))
	if err := waitPort(ctx, l.unit("builder"), envPort(l, "builder", st.Port), 3*time.Minute); err != nil {
		return undo, err
	}
	prune(l, to, undo.Version)
	pruneBuildkit(l)
	st.Version = to
	st.UpdatedAt = time.Now().UTC()
	return undo, st.Save()
}
