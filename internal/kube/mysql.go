package kube

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ansibleforms/installer/internal/compose"
	"github.com/ansibleforms/installer/internal/i18n"
	"github.com/ansibleforms/installer/internal/releases"
	"github.com/ansibleforms/installer/internal/state"
	"github.com/ansibleforms/installer/internal/system"
	"github.com/ansibleforms/installer/internal/ui"
)

// ─── the chart's MySQL moved to one without mysql_native_password ─────────────
//
// From 7.7.0 the chart runs MySQL 9.7, which no longer has mysql_native_password: it refuses to
// start on a my.cnf that turns it on (mysql.config in the values), and a user on it can no longer
// sign in (compose/mysql.go has the whole story). Before anything changes, the upgrade asks the
// running MySQL for such users and looks for the line in the values, and stops with what to do.
//
// MySQL 9.7 upgrades its files on its first start, and MySQL 8.4 cannot start on them any more.
// The volume cannot be set aside as a folder is on Docker, so a rollback keeps MySQL 9.7, on which
// the older versions of the app run too: the backup is loaded, and the previous chart installed
// with that image. The state keeps it for the next upgrades below 7.7.0.

// mysql9Chart is the first chart that runs MySQL 9.
var mysql9Chart = releases.Version{Major: 7, Minor: 7}

// Prep is what an upgrade changes in the chart's MySQL, and what stops it.
type Prep struct {
	// MySQLFrom and MySQLTo are the images it moves from and to ("" : no move to a MySQL without
	// mysql_native_password).
	MySQLFrom, MySQLTo string
	// Blocked says what to do before the upgrade ("" : nothing).
	Blocked string
}

// Describe says that the database moves to another MySQL, for the upgrade's question.
//
// Returns:
//
//	The text, none when it does not.
func (p *Prep) Describe() []string {
	if p == nil || p.MySQLTo == "" {
		return nil
	}
	return []string{i18n.T("compose.mysqlMove", "from", compose.MySQLVersion(p.MySQLFrom), "to", compose.MySQLVersion(p.MySQLTo))}
}

// mysqlValues are the values of the chart's MySQL.
type mysqlValues struct {
	MySQL struct {
		Enabled *bool   `yaml:"enabled"`
		Config  *string `yaml:"config"`
	} `yaml:"mysql"`
	Containers struct {
		MySQL struct {
			Image string `yaml:"image"`
		} `yaml:"mysql"`
	} `yaml:"containers"`
}

// Prepare works out whether an upgrade moves the chart's MySQL to one without
// mysql_native_password, and if so what stops it: the users on it, and the line of my.cnf in the
// values. Nothing is changed.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation (its database running), with the values files of the upgrade.
//	to: the version upgraded to.
//
// Returns:
//
//	The move, and what stops it; empty for a Runner, a builder and an external database.
//
// Errors:
//
//	When the cluster, the chart or a values file cannot be read, or the database be asked.
func Prepare(ctx context.Context, st *state.State, to string) (*Prep, error) {
	p := &Prep{}
	if st.Role == "runner" || st.Role == "builder" || pinnedMySQL(st, to) != "" {
		return p, nil
	}
	from, err := system.Output(ctx, "", "kubectl", "-n", st.Namespace, "get", mysqlDeploy(st), "--ignore-not-found", "-o", "jsonpath={.spec.template.spec.containers[0].image}")
	if err != nil {
		return nil, err
	}
	if from == "" {
		return p, nil // the chart runs no MySQL
	}
	next, config, file, err := nextMySQL(ctx, st, to)
	if err != nil {
		return nil, err
	}
	if !compose.NativeRemoved(from, next) {
		return p, nil
	}
	p.MySQLFrom, p.MySQLTo = from, next
	out, err := system.Input(ctx, "", compose.NativeUsersSQL, "kubectl", "-n", st.Namespace, "exec", "-i", mysqlDeploy(st), "--", "sh", "-c", compose.MySQLScript)
	if err != nil {
		return nil, err
	}
	users, err := compose.ParseUsers(out)
	if err != nil {
		return nil, err
	}
	var blocked []string
	version := compose.MySQLVersion(next)
	if len(users) > 0 {
		names, commands := compose.MoveUsers(users)
		blocked = append(blocked, i18n.T("kube.mysqlUsers", "to", version, "users", names,
			"exec", "  kubectl -n "+st.Namespace+" exec -it "+mysqlDeploy(st)+" -- mysql -uroot -p", "commands", commands))
	}
	if _, on := compose.DropNativePassword(config); on {
		blocked = append(blocked, i18n.T("kube.mysqlConfig", "to", version, "file", file))
	}
	if len(blocked) > 0 {
		p.Blocked = strings.Join(append(blocked, i18n.T("kube.mysqlThen")), "\n\n")
	}
	return p, nil
}

// nextMySQL is the MySQL an upgrade runs, as helm works it out: the chart's default, then the
// installer's values file, then the person's own.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//	to: the version upgraded to.
//
// Returns:
//
//	Its image ("" when the values turn the chart's MySQL off), the my.cnf the values give it, and
//	the values file that does ("" when none does).
//
// Errors:
//
//	When a values file or the chart cannot be read.
func nextMySQL(ctx context.Context, st *state.State, to string) (string, string, string, error) {
	image, config, file, enabled := "", "", "", true
	for _, path := range []string{st.ValuesFile, st.ExtraValues} {
		if path == "" {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "", "", "", err
		}
		var v mysqlValues
		if err := yaml.Unmarshal(data, &v); err != nil {
			return "", "", "", fmt.Errorf("%s: %w", path, err)
		}
		if v.MySQL.Enabled != nil {
			enabled = *v.MySQL.Enabled
		}
		if v.MySQL.Config != nil {
			config, file = *v.MySQL.Config, path
		}
		if v.Containers.MySQL.Image != "" {
			image = v.Containers.MySQL.Image
		}
	}
	if !enabled {
		return "", "", "", nil
	}
	if image == "" {
		out, err := system.Output(ctx, "", "helm", "show", "values", chart(), "--version", to)
		if err != nil {
			return "", "", "", chartHint(err, to)
		}
		var v mysqlValues
		if err := yaml.Unmarshal([]byte(out), &v); err != nil {
			return "", "", "", fmt.Errorf("helm show values: %w", err)
		}
		image = v.Containers.MySQL.Image
	}
	return image, config, file, nil
}

// pinnedMySQL is the MySQL image a chart has to run in place of its own: the one a rollback kept,
// for a chart from before MySQL 9.
//
// Args:
//
//	st: the installation.
//	version: the chart's version.
//
// Returns:
//
//	The image, "" when the chart runs its own.
func pinnedMySQL(st *state.State, version string) string {
	if v, err := releases.ParseVersion(version); err != nil || v.Compare(mysql9Chart) >= 0 {
		return ""
	}
	return st.MySQLImage
}

// mysqlStarted tells whether a MySQL image started in the release, and so may have upgraded the
// data: it did unless its pod is seen waiting (an image that cannot be pulled) or still the old
// one's.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//	image: the image.
//
// Returns:
//
//	True when it did, or when kubectl cannot tell.
func mysqlStarted(ctx context.Context, st *state.State, image string) bool {
	// a pod a line: its image, and its container's ID once one was made
	out, err := system.Output(ctx, "", "kubectl", "-n", st.Namespace, "get", "pods", "-l", selector(st.Release)+",app.kubernetes.io/component=database",
		"-o", `jsonpath={range .items[*]}{.spec.containers[0].image}{" "}{.status.containerStatuses[0].containerID}{"\n"}{end}`)
	if err != nil || out == "" {
		return true
	}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == image {
			return true
		}
	}
	return false
}

// previousChart is where the chart of an older version comes from: AF_CHART when it is an address
// with versions, else the published one (a folder or a .tgz holds one version only, the new one).
//
// Returns:
//
//	The chart's address.
func previousChart() string {
	c := chart()
	if _, err := os.Stat(c); err == nil || strings.HasSuffix(c, ".tgz") {
		return Chart
	}
	return c
}

// rollbackMySQL goes back to the version before an upgrade whose new MySQL started: the app
// stopped, the backup loaded in the new MySQL, then the previous chart installed with the values
// of before and that MySQL's image, which starts the app again.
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
func rollbackMySQL(ctx context.Context, st *state.State, undo *Undo) error {
	server := "deploy/" + st.Release + "-server"
	if err := system.Run(ctx, "", "kubectl", "-n", st.Namespace, "scale", server, "--replicas=0"); err != nil {
		return err
	}
	// kubectl fails when there is no pod left to wait for
	_, _ = system.Output(ctx, "", "kubectl", "-n", st.Namespace, "wait", "--for=delete", "pod", "-l", selector(st.Release)+",app.kubernetes.io/component=server", "--timeout=90s")
	// MySQL may still be upgrading its files, which can be why the upgrade failed
	if err := system.Run(ctx, "", "kubectl", "-n", st.Namespace, "rollout", "status", mysqlDeploy(st), "--timeout=10m"); err != nil {
		return err
	}
	ui.Step(i18n.T("compose.restoring", "file", undo.Dump))
	if err := system.FromFile(ctx, "", undo.Dump, "kubectl", "-n", st.Namespace, "exec", "-i", mysqlDeploy(st), "--", "sh", "-c", restoreScript); err != nil {
		return err
	}
	// kept from here on, also when helm fails now: the files are this MySQL's
	st.MySQLImage = undo.MySQLTo
	if err := st.Save(); err != nil {
		return err
	}
	if err := system.Run(ctx, "", "helm", "upgrade", st.Release, previousChart(), "--version", undo.Version, "--namespace", st.Namespace,
		"--values", undo.Values, "--set", "containers.mysql.image="+undo.MySQLTo, "--wait", "--timeout", "15m"); err != nil {
		return err
	}
	ui.Warn(i18n.T("kube.mysqlKept", "image", undo.MySQLTo))
	return nil
}

// Check tells what stops the upgrade.
//
// Errors:
//
//	What to do first, when something has to be done.
func (p *Prep) Check() error {
	if p.Blocked != "" {
		return errors.New(p.Blocked)
	}
	return nil
}
