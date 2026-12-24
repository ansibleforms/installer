package compose

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ansibleforms/installer/internal/i18n"
	"github.com/ansibleforms/installer/internal/state"
	"github.com/ansibleforms/installer/internal/system"
	"github.com/ansibleforms/installer/internal/ui"
)

// ─── backups ──────────────────────────────────────────────────────────────────

// backupDir is where the installer keeps its own backups, next to the data (not in it: the
// data folder belongs to the containers' user).
//
// Args:
//
//	st: the installation.
//
// Returns:
//
//	The folder.
func backupDir(st *state.State) string {
	return filepath.Join(st.Dir, "installer-backups")
}

// the database's dump inside its container : every object of the AnsibleForms schema, the
// schema dropped and made again on a restore, read with the root password MySQL itself holds ;
// without the GTID state, which a restore into the same MySQL refuses (GTIDs are on in MySQL 9)
const dumpScript = `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysqldump -uroot --single-transaction --routines --triggers --set-gtid-purged=OFF --add-drop-database --databases AnsibleForms`
const restoreScript = `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot`

// isVersion tells whether the version the app reports after an upgrade is the one it went to:
// that version, or a release candidate of it (7.9.0-rc.1538.38 for 7.9.0) when AF_APP_IMAGE
// names the image, as it does to try a candidate before its release.
//
// Args:
//
//	got: the version the app reports.
//	want: the version upgraded to (7.9.0).
//
// Returns:
//
//	True when it is that version.
func isVersion(got, want string) bool {
	return got == want || os.Getenv("AF_APP_IMAGE") != "" && strings.HasPrefix(got, want+"-rc.")
}

// Backup dumps a controller's database and keeps a copy of its compose file and .env.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//
// Returns:
//
//	The dump's path.
//
// Errors:
//
//	For a runner or a builder (its controller holds the data), or when the dump fails.
func Backup(ctx context.Context, st *state.State) (string, error) {
	switch st.Role {
	case RoleRunner:
		return "", errors.New(i18n.T("compose.runnerNoBackup"))
	case RoleBuilder:
		return "", errors.New(i18n.T("compose.builderNoBackup"))
	}
	if err := readyPodman(ctx, system.Runtime(st.Runtime)); err != nil {
		return "", err
	}
	if err := repoComposeName(st.Dir); err != nil {
		return "", err
	}
	dir := backupDir(st)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	stamp := time.Now().Format("20060102-150405")
	dump := filepath.Join(dir, fmt.Sprintf("ansibleforms-%s-%s.sql", st.Version, stamp))
	name, args := composeCmd(system.Runtime(st.Runtime), Project(st), "exec", "-T", "mysqldb", "sh", "-c", dumpScript)
	ui.Step(i18n.T("compose.dumping"))
	if err := system.ToFile(ctx, st.Dir, dump, name, args...); err != nil {
		return "", err
	}
	for _, f := range []string{"docker-compose.yml", ".env"} {
		if err := CopyFile(filepath.Join(st.Dir, f), filepath.Join(dir, fmt.Sprintf("%s.%s.%s", f, st.Version, stamp)), 0o600); err != nil {
			return "", err
		}
	}
	return dump, nil
}

// restore loads a dump into a controller's database.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//	dump: the dump's path.
//
// Errors:
//
//	When the restore fails.
func restore(ctx context.Context, st *state.State, dump string) error {
	name, args := composeCmd(system.Runtime(st.Runtime), Project(st), "exec", "-T", "mysqldb", "sh", "-c", restoreScript)
	return system.FromFile(ctx, st.Dir, dump, name, args...)
}

// repoComposeName makes the folder's compose file docker-compose.yml, the name the docker
// repository uses and the upgrade writes. A project taken over that was started from
// compose.yaml, compose.yml or docker-compose.yaml has that file renamed, and the other
// compose files beside it, which compose would not read, moved aside (<name>.<time>.bak):
// otherwise compose would go on reading the old file after the upgrade wrote the new one.
//
// Args:
//
//	dir: the installation folder.
//
// Errors:
//
//	When a file cannot be renamed.
func repoComposeName(dir string) error {
	var found []string
	for _, name := range composeNames[:4] {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			found = append(found, name)
		}
	}
	// none (the upgrade says so when it reads it), or docker-compose.yml alone: it is the last
	// name compose looks for, so the first one found only when no other is there
	if len(found) == 0 || found[0] == "docker-compose.yml" {
		return nil
	}
	// the others set aside first, then the first one renamed, each said once it is done
	stamp := time.Now().Format("20060102-150405")
	type move struct{ from, to, note string }
	var moves []move
	for _, name := range found[1:] {
		aside := name + "." + stamp + ".bak"
		moves = append(moves, move{name, aside, i18n.T("compose.composeAside", "file", name, "aside", aside)})
	}
	moves = append(moves, move{found[0], "docker-compose.yml", i18n.T("compose.composeRenamed", "file", found[0])})
	for _, m := range moves {
		if err := os.Rename(filepath.Join(dir, m.from), filepath.Join(dir, m.to)); err != nil {
			return err
		}
		ui.Muted(m.note)
	}
	return nil
}

// ─── upgrade ──────────────────────────────────────────────────────────────────

// Undo is what a failed upgrade needs to go back: the version, compose file and dump before,
// and the .env, seed and database my.cnf before the new version's keys and seed were written
// and mysql_native_password left my.cnf ("" : unchanged).
type Undo struct {
	Version string
	Compose string
	Dump    string
	Env     string
	Seed    string
	MyCnf   string
	// Config is config.yaml as it was before an upgrade that crosses 7.11.0 (nil : it does not),
	// which moves the roles, the categories and the constants out of it (config.go).
	Config *SavedConfig
	// Users is the file of the database users besides root and the app's user, saved next to
	// the dump before a move to a newer MySQL line ("" : none), made again by a rollback that
	// starts the old MySQL on a new data folder.
	Users string
	// MySQLData is the database's data folder when the upgrade moves it to a newer MySQL line
	// (mysql.go), MySQLTo that MySQL's version, Started set once the new containers were
	// started: the new MySQL may have upgraded the data, which the old one cannot start on.
	MySQLData string
	MySQLTo   string
	Started   bool
}

// Upgrade moves an installation to another version: a backup first (a controller), the new
// compose file, the keys its .env lacks and its seed (Prepare), the new images, then waits
// for it to answer at that version.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation (saved with the new version once it answers).
//	to: the version to upgrade to.
//	prep: what changes in the .env and the seed, from Prepare (nil : worked out here).
//
// Returns:
//
//	What Rollback needs, set as soon as the backup is made (also when an error follows).
//
// Errors:
//
//	When a step fails.
func Upgrade(ctx context.Context, st *state.State, to string, prep *Prep) (*Undo, error) {
	undo := &Undo{Version: st.Version}
	// compose on Podman settled before the backup and anything changes
	if err := readyPodman(ctx, system.Runtime(st.Runtime)); err != nil {
		return nil, err
	}
	if err := repoComposeName(st.Dir); err != nil {
		return nil, err
	}
	composeFile := filepath.Join(st.Dir, "docker-compose.yml")
	old, err := os.ReadFile(composeFile)
	if err != nil {
		return nil, err
	}
	undo.Compose = string(old)

	if agent(st.Role) {
		// the .env as it was: a runner's engine settings go into it below
		envFile, err := os.ReadFile(filepath.Join(st.Dir, ".env"))
		if err != nil {
			return nil, err
		}
		undo.Env = string(envFile)
		// a runner's or a builder's compose file is the installer's own: written again for
		// the new version
		content := runnerComposeFor(to, st.Name)
		if st.Role == RoleBuilder {
			content = builderComposeFor(to, st.Name, system.Runtime(st.Runtime))
		}
		if err := os.WriteFile(composeFile, []byte(content), 0o644); err != nil {
			return undo, err
		}
	} else {
		if prep == nil {
			if prep, err = Prepare(ctx, st, to); err != nil {
				return nil, err
			}
		}
		if err := prep.Check(); err != nil {
			return nil, err
		}
		// a database user put on mysql_native_password since the review stops it here too,
		// before the backup: nothing to roll back
		if err := checkMySQL(ctx, st, prep); err != nil {
			return nil, err
		}
		dump, err := Backup(ctx, st)
		if err != nil {
			return nil, err
		}
		undo.Dump = dump
		ui.Done(i18n.T("compose.backedUp", "file", dump))
		// config.yaml, which 7.11.0 takes the roles, categories and constants out of, before the
		// new version's data files are added (the backup just copied the .env: it can be read)
		envFile, _ := os.ReadFile(filepath.Join(st.Dir, ".env"))
		if undo.Config, err = SaveConfig(ctx, dataShell(system.Runtime(st.Runtime), filepath.Join(st.Dir, "data")), st.Version, to,
			configPath(string(envFile)), strings.TrimSuffix(dump, ".sql")+".config.yaml"); err != nil {
			return nil, err
		}
		// a move to a newer MySQL line: the users the old MySQL would not make again on a new
		// data folder saved for a rollback, before anything changes (mysql.go)
		if prep.MySQLTo != "" {
			if undo.Users, err = saveUsers(ctx, st, dump); err != nil {
				return undo, err
			}
		}
		// a database moved to a MySQL without mysql_native_password: its users and its my.cnf
		// made ready while the current MySQL still runs (mysql.go)
		if err := moveMySQL(ctx, st, prep, undo); err != nil {
			return undo, err
		}
		if prep.MySQLTo != "" {
			undo.MySQLData, undo.MySQLTo = mysqlDataDir(undo.Compose, st.Dir), prep.MySQLTo
		}
		ui.Step(i18n.T("compose.fetching"))
		// the new compose file, and the data files the new version brings (a new playbook);
		// the files the installation has are kept as they are
		if _, _, err := Fetch(ctx, to, st.Dir, func(rel string) bool { return rel == "docker-compose.yml" }, false); err != nil {
			return undo, err
		}
		if _, added, err := Fetch(ctx, to, st.Dir, func(rel string) bool { return strings.HasPrefix(rel, "data/") || rel == "data" }, true); err != nil {
			return undo, err
		} else if len(added) > 0 {
			ui.Muted(i18n.T("compose.addedFiles", "files", strings.Join(added, ", ")))
			// only what was added : MySQL's files in data/mysql stay its user's
			if err := ownAdded(ctx, system.Runtime(st.Runtime), filepath.Join(st.Dir, "data"), added); err != nil {
				return undo, err
			}
		}
		if err := applyPrep(st, prep, to, undo); err != nil {
			return undo, err
		}
		if err := pinCompose(st.Dir, to, st.Name); err != nil {
			return undo, err
		}
	}
	// from 7.9.0 the RTE is the Go Runner: the engine's socket in the .env, the folders the
	// jobs get (data/python, data/vars, data/uploads) made and given to the containers' user
	// (a builder starts no job and has no data folder)
	if st.Role != RoleBuilder {
		if err := prepareEngine(ctx, system.Runtime(st.Runtime), st.Dir); err != nil {
			return undo, err
		}
		if err := own(ctx, system.Runtime(st.Runtime), filepath.Join(st.Dir, "data"), true, []string{"python", "vars", "uploads"}); err != nil {
			return undo, err
		}
	}

	ui.Step(i18n.T("compose.pulling"))
	// an image that is only on this server (loaded from a file, a mirror) is not an error : up
	// pulls what is still missing and says so if it cannot
	if err := pullImages(ctx, st); err != nil {
		return undo, err
	}
	ui.Step(i18n.T("compose.starting"))
	undo.Started = true
	if err := runCompose(ctx, st, "up", "-d"); err != nil {
		return undo, err
	}
	if agent(st.Role) {
		if err := waitHealthy(ctx, st, agentContainer(st.Name, st.Role), 5*time.Minute); err != nil {
			return undo, err
		}
	} else {
		ui.Step(i18n.T("compose.waiting"))
		got, err := waitApp(ctx, URL(st), 15*time.Minute)
		if err != nil {
			return undo, err
		}
		if got != "" && !isVersion(got, to) {
			return undo, errors.New(i18n.T("compose.wrongVersion", "got", got, "want", to))
		}
	}
	st.Version = to
	st.UpdatedAt = time.Now().UTC()
	return undo, st.Save()
}

// Rollback goes back to the version before a failed upgrade: its compose file, .env, seed and
// my.cnf, and for a controller its config.yaml as it was before 7.11.0 (config.go) and its
// database as the backup holds it (a new version may have changed the schema). After a move to
// a newer MySQL line, its data folder is moved aside first, the old MySQL starts on a new one,
// and the database users other than root and the app's user are made again from the file saved
// before the switch (a failure there is only a warning).
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//	undo: what Upgrade kept.
//
// Errors:
//
//	When a step fails; the backup stays where it is for a restore by hand.
func Rollback(ctx context.Context, st *state.State, undo *Undo) error {
	ui.Step(i18n.T("compose.rollingBack", "version", undo.Version))
	if !agent(st.Role) {
		_ = runCompose(ctx, st, "stop", "app", "rte")
	}
	if err := os.WriteFile(filepath.Join(st.Dir, "docker-compose.yml"), []byte(undo.Compose), 0o644); err != nil {
		return err
	}
	if err := restorePrep(st, undo); err != nil {
		return err
	}
	undo.Config.Restore(ctx, dataShell(system.Runtime(st.Runtime), filepath.Join(st.Dir, "data")))
	if !agent(st.Role) && undo.Dump != "" {
		// the newer MySQL may have upgraded the data, which the old one cannot start on: the
		// data moved aside, the old MySQL starts on a new folder and the backup is loaded in it
		aside := ""
		if undo.MySQLData != "" && undo.Started {
			if err := runCompose(ctx, st, "stop", "mysqldb"); err != nil {
				return err
			}
			var err error
			if aside, err = moveDataAside(ctx, system.Runtime(st.Runtime), undo.MySQLData, undo.MySQLTo); err != nil {
				return err
			}
			ui.Warn(i18n.T("compose.mysqlAside", "version", undo.MySQLTo, "dir", aside))
		}
		if err := runCompose(ctx, st, "up", "-d", "mysqldb"); err != nil {
			return err
		}
		if err := waitHealthy(ctx, st, st.Name+"_db", 5*time.Minute); err != nil {
			return err
		}
		ui.Step(i18n.T("compose.restoring", "file", undo.Dump))
		if err := restore(ctx, st, undo.Dump); err != nil {
			return err
		}
		// the new folder has root and the app's user only: the others made again from the
		// file saved before the switch, a failure only said (the file stays for a load by hand)
		if aside != "" && undo.Users != "" {
			if msg := replayUsers(ctx, st, undo.Users); msg != "" {
				ui.Warn(msg)
			}
		}
	}
	if err := runCompose(ctx, st, "up", "-d"); err != nil {
		return err
	}
	st.Version = undo.Version
	return st.Save()
}

// ─── status and uninstall ─────────────────────────────────────────────────────

// URL is where a controller answers on this server.
//
// Args:
//
//	st: the installation.
//
// Returns:
//
//	Its address.
func URL(st *state.State) string {
	scheme := "https"
	if !st.HTTPS {
		scheme = "http"
	}
	return fmt.Sprintf("%s://localhost:%d", scheme, st.Port)
}

// Status shows the containers and, for a controller, the version it answers with.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//
// Errors:
//
//	When compose cannot list them.
func Status(ctx context.Context, st *state.State) error {
	if err := runCompose(ctx, st, "ps"); err != nil {
		return err
	}
	if !agent(st.Role) {
		if v, err := waitApp(ctx, URL(st), 5*time.Second); err == nil {
			ui.Done(i18n.T("status.answers", "url", URL(st), "version", v))
		} else {
			ui.Warn(i18n.T("status.noAnswer", "url", URL(st)))
		}
	}
	return nil
}

// Uninstall stops and removes the containers, the systemd unit, and with purge the folder
// and its data (a builder's volume too).
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//	purge: also delete the folder (the database, forms, playbooks...).
//
// Errors:
//
//	When a step fails.
func Uninstall(ctx context.Context, st *state.State, purge bool) error {
	removeSystemd(ctx, st)
	down := []string{"down"}
	builder := st.Role == RoleBuilder
	if purge && builder {
		// its work (spool, BuildKit's cache) is on its volume, not in the folder
		down = append(down, "--volumes")
	}
	if err := runCompose(ctx, st, down...); err != nil {
		return err
	}
	if purge {
		ui.Step(i18n.T("uninstall.deleting", "dir", st.Dir))
		// a builder's folder holds the installer's two files only, which are this user's own
		remove := func() error { return removeAll(ctx, system.Runtime(st.Runtime), st.Dir) }
		if builder {
			remove = func() error { return os.RemoveAll(st.Dir) }
		}
		if err := remove(); err != nil {
			return err
		}
	}
	return state.Remove()
}

// removeAll deletes the installation folder, whose data belongs to the containers' user.
//
// Args:
//
//	ctx: the context, to cancel.
//	r: the runtime.
//	dir: the folder.
//
// Errors:
//
//	When it cannot be deleted.
func removeAll(ctx context.Context, r system.Runtime, dir string) error {
	switch {
	case geteuid() == 0:
	case r == system.Podman:
		if err := system.Run(ctx, "", "podman", "unshare", "rm", "-rf", filepath.Join(dir, "data")); err != nil {
			return err
		}
	default:
		// the data belongs to the containers' users (the database's to mysql, uid 999), not to
		// whoever runs the installer : a short container deletes it, as root inside
		if err := system.Run(ctx, "", "docker", "run", "--rm", "-v", dir+":/d", "busybox", "rm", "-rf", "/d/data"); err != nil {
			return err
		}
	}
	return os.RemoveAll(dir)
}

// ─── Podman at boot ───────────────────────────────────────────────────────────

// unitName is the systemd unit of an instance.
//
// Args:
//
//	st: the installation.
//
// Returns:
//
//	Its name.
func unitName(st *state.State) string {
	return "ansibleforms-" + st.Name + ".service"
}

// unitPath is where the unit goes: the system's for root, the user's own otherwise.
//
// Args:
//
//	st: the installation.
//
// Returns:
//
//	Its path.
func unitPath(st *state.State) string {
	if geteuid() == 0 {
		return systemdDir + unitName(st)
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config/systemd/user", unitName(st))
}

// writeSystemd makes Podman start the instance at boot (Podman has no daemon to restart its
// containers): a unit that brings the compose project up, enabled now.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//
// Errors:
//
//	When systemd is not there or a step fails.
func writeSystemd(ctx context.Context, st *state.State) error {
	if !system.Has("systemctl") {
		return errors.New("systemctl not found")
	}
	podman, err := system.Output(ctx, "", "sh", "-c", "command -v podman")
	if err != nil {
		return err
	}
	unit := fmt.Sprintf(`[Unit]
Description=AnsibleForms (%s)
Wants=network-online.target
After=network-online.target

[Service]
Type=oneshot
RemainAfterExit=yes
WorkingDirectory=%s
ExecStart=%s compose -p %s up -d
ExecStop=%s compose -p %s stop
TimeoutStartSec=600

[Install]
WantedBy=%s
`, st.Name, st.Dir, podman, Project(st), podman, Project(st), map[bool]string{true: "multi-user.target", false: "default.target"}[geteuid() == 0])
	p := unitPath(st)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(p, []byte(unit), 0o644); err != nil {
		return err
	}
	ctl := []string{}
	if geteuid() != 0 {
		ctl = append(ctl, "--user")
		// a user's units only run while the user is logged in, unless it lingers
		if user := os.Getenv("USER"); user != "" {
			_ = system.Run(ctx, "", "loginctl", "enable-linger", user)
		}
	}
	if err := system.Run(ctx, "", "systemctl", append(ctl, "daemon-reload")...); err != nil {
		return err
	}
	return system.Run(ctx, "", "systemctl", append(ctl, "enable", unitName(st))...)
}

// removeSystemd takes the unit away again (uninstall); nothing when there is none.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
func removeSystemd(ctx context.Context, st *state.State) {
	p := unitPath(st)
	if _, err := os.Stat(p); err != nil {
		return
	}
	ctl := []string{}
	if geteuid() != 0 {
		ctl = append(ctl, "--user")
	}
	_ = system.Run(ctx, "", "systemctl", append(ctl, "disable", unitName(st))...)
	_ = os.Remove(p)
	_ = system.Run(ctx, "", "systemctl", append(ctl, "daemon-reload")...)
}

// ─── runners ──────────────────────────────────────────────────────────────────

// ParseJoin checks a join token, as Connections > Runners > Join tokens shows it (afj_...).
//
// Args:
//
//	s: the token pasted or given with --join.
//
// Returns:
//
//	The token, spaces around it trimmed.
//
// Errors:
//
//	When it is not a join token.
func ParseJoin(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "afj_") || len(s) == len("afj_") {
		return "", errors.New(i18n.T("join.invalid"))
	}
	return s, nil
}

// Fingerprint is a token's fingerprint as AnsibleForms shows it on a runner waiting for
// approval: the first 8 hexadecimal digits of its SHA-256, as abcd-ef12.
//
// Args:
//
//	token: the RTE's token.
//
// Returns:
//
//	The fingerprint.
func Fingerprint(token string) string {
	sum := sha256.Sum256([]byte(token))
	h := hex.EncodeToString(sum[:])
	return h[:4] + "-" + h[4:8]
}

// OutboundIP is this server's address on the network : the one its default route leaves from
// (nothing is sent).
//
// Returns:
//
//	The address, "" when there is no network.
func OutboundIP() string {
	conn, err := net.Dial("udp", outboundTarget) // TEST-NET-3 : never reached, only routed
	if err != nil {
		return ""
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).IP.String()
}

// FreePort finds a free port on the host, from a preferred one upwards.
//
// Args:
//
//	host: the address to bind (127.0.0.1, 0.0.0.0).
//	from: the preferred port.
//
// Returns:
//
//	The first port that can be bound.
func FreePort(host string, from int) int {
	for p := from; p < from+100; p++ {
		l, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(p)))
		if err == nil {
			l.Close()
			return p
		}
	}
	return from
}
