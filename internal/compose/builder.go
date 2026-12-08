package compose

// ─── the RTE builder ──────────────────────────────────────────────────────────
//
// A builder builds the RTE images a controller's Designer defines and pushes them to their
// registry. It dials the controller like an outbound runner, over one WebSocket, and joins
// with a join token or an admin's approval under Connections > Builders. It runs a rootless
// BuildKit in its own container, which needs seccomp and AppArmor unconfined, and keeps its
// spool, its builds' files and BuildKit's cache on a volume of its own. It has no database,
// no data folder and no port on the host: its probes answer inside its container only.

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/ansibleforms/installer/internal/system"
)

// builderCompose is a builder's compose file: the builder alone, with the security options
// its rootless BuildKit needs and a named volume for its work folder. A named volume, not a
// folder of the host: the image's own work/run folder (XDG_RUNTIME_DIR, mode 700) is copied
// into it on the first start, and BuildKit's files of its user namespace stay off the host's.
const builderCompose = `# AnsibleForms RTE builder, written by the AnsibleForms installer.
# It builds the RTE images the controller at CONTROLLER_URL (see .env) defines, and pushes them
# to their registry. It dials the controller over one WebSocket and holds no database
# credentials. Its rootless BuildKit needs seccomp and AppArmor unconfined ; the volume work
# keeps its spool, its builds' files and BuildKit's cache.
services:
  builder:
    image: {{IMAGE}}
    container_name: {{NAME}}
    restart: unless-stopped
{{ROOTLESS}}    security_opt:
      - seccomp=unconfined
      - apparmor=unconfined
    env_file:
      - ./.env
    environment:
      - PORT=8000
      - BUILDER_WORK_PATH=/home/node/work
    healthcheck:
      test: ["CMD", "ansibleforms-rte-builder", "health"]
      interval: 10s
      timeout: 5s
      retries: 30
      start_period: 30s
    volumes:
      - work:/home/node/work
volumes:
  work:
`

// builderRootless is what a builder's compose file adds under rootless Podman: the container's
// root, privileged. rootlesskit cannot map the image's subordinate ids in the user namespace
// rootless Podman already made, so the builder, run as its root, starts BuildKit directly.
// That root is the host user's own unprivileged id, and privileged grants capabilities only in
// that user's namespace: the container gets nothing on the host its user does not have.
const builderRootless = `    # rootless Podman : the container's root is this server's user, privileged in its user
    # namespace only ; the builder starts its BuildKit directly as that root (rootlesskit
    # cannot map ids again inside that namespace)
    user: "0:0"
    privileged: true
`

// BuilderImage is the RTE builder's image : AF_BUILDER_IMAGE (a mirror, a test build), else
// the published one at the version.
//
// Args:
//
//	version: the AnsibleForms version.
//
// Returns:
//
//	The image.
func BuilderImage(version string) string {
	if img := os.Getenv("AF_BUILDER_IMAGE"); img != "" {
		return img
	}
	return "ghcr.io/ansibleforms/ansibleforms-rte-builder:" + version
}

// rootlessPodman tells whether a runtime is rootless Podman: Podman run by a user other than
// root, as findEngine tells it for a runner's socket.
//
// Args:
//
//	r: the runtime.
//
// Returns:
//
//	True for Podman when the installer does not run as root.
func rootlessPodman(r system.Runtime) bool {
	return r == system.Podman && geteuid() != 0
}

// builderComposeFor is a builder's compose file for a version, an instance and a runtime: under
// rootless Podman its container runs as its root, privileged (builderRootless) ; Docker and
// rootful Podman as the image's user.
//
// Args:
//
//	version: the AnsibleForms version.
//	name: the instance's name.
//	r: the runtime.
//
// Returns:
//
//	The compose file.
func builderComposeFor(version, name string, r system.Runtime) string {
	rootless := ""
	if rootlessPodman(r) {
		rootless = builderRootless
	}
	return strings.NewReplacer("{{IMAGE}}", BuilderImage(version), "{{NAME}}", name, "{{ROOTLESS}}", rootless).Replace(builderCompose)
}

// writeBuilder writes a builder's files: its compose file, and its .env with the controller's
// address, its name and a token of its own (the join token too, when one was given).
//
// Args:
//
//	o: the answers (o.Runner holds the controller, the join token and the token).
//
// Returns:
//
//	Its token, whose fingerprint the end shows for its approval.
//
// Errors:
//
//	When a file cannot be written.
func writeBuilder(o Options) (*Result, error) {
	r := o.Runner
	token := r.Token
	if token == "" {
		token = Secret(32)
	}
	lines := []string{
		"# AnsibleForms RTE builder, written by the AnsibleForms installer",
		"# the controller it dials : its address as people open it",
		"CONTROLLER_URL=" + r.AppURL,
		"# its name under Connections > Builders",
		"RTE_NAME=" + orDefault(r.RteName, o.Name),
		"# its own token : the controller keeps it for it once it joins",
		"RTE_TOKEN=" + token,
	}
	if r.JoinToken != "" {
		lines = append(lines, "# the join token that approves it at once, presented once", "RTE_JOIN_TOKEN="+r.JoinToken)
	}
	if r.TrustAppCert {
		lines = append(lines, "# the controller's certificate is self-signed : accepted as it is", "CONTROLLER_TLS_VERIFY=0")
	}
	lines = append(lines, "# how many builds it runs at once (1 by default) : more on a host with the CPU, memory and disk", "# BUILDER_MAX_JOBS=1")
	// its compose file and its settings, the settings readable by their owner only
	for _, f := range []struct {
		name, content string
		mode          os.FileMode
	}{{"docker-compose.yml", builderComposeFor(o.Version, o.Name, o.Runtime), 0o644}, {".env", strings.Join(lines, "\n") + "\n", 0o600}} {
		if err := os.WriteFile(filepath.Join(o.Dir, f.name), []byte(f.content), f.mode); err != nil {
			return nil, err
		}
	}
	return &Result{Token: token}, nil
}

// agentContainer is the container whose health tells a runner or a builder is up: a runner's
// RTE (<name>_rte), or the builder, named as its instance (it is its one container).
//
// Args:
//
//	name: the instance's name.
//	role: runner or builder.
//
// Returns:
//
//	The container's name.
func agentContainer(name, role string) string {
	if role == RoleBuilder {
		return name
	}
	return name + "_rte"
}

// agent tells whether a role is a runner or a builder: a part that dials a controller
// elsewhere, with no database nor app of its own. Anything else is a controller (an
// installation remembered without a role included, as before).
//
// Args:
//
//	role: the installation's role.
//
// Returns:
//
//	True for a runner or a builder.
func agent(role string) bool {
	return role == RoleRunner || role == RoleBuilder
}
