// Package kube installs, upgrades and backs up AnsibleForms on Kubernetes with its Helm
// chart (ansibleforms/helm-charts), through the helm and kubectl commands.
package kube

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/ansibleforms/installer/internal/compose"
	"github.com/ansibleforms/installer/internal/i18n"
	"github.com/ansibleforms/installer/internal/state"
	"github.com/ansibleforms/installer/internal/system"
	"github.com/ansibleforms/installer/internal/ui"
)

// Chart is the chart's OCI address; its versions follow the app's (7.3.0).
const Chart = "oci://ghcr.io/ansibleforms/charts/ansibleforms"

// chart is the chart helm installs from : AF_CHART (a chart folder or .tgz, a test build of
// the chart or a copy for an air-gapped cluster, or another address such as a mirror), else
// the published one. Helm ignores the version for a chart folder or file.
//
// Returns:
//
//	The chart's folder, file or address.
func chart() string {
	if c := os.Getenv("AF_CHART"); c != "" {
		return c
	}
	return Chart
}

// Options are the answers of a Kubernetes installation.
type Options struct {
	Version   string
	Namespace string
	Release   string
	// Hostname is the address the ingress serves (ansibleforms.example.com).
	Hostname string
	// IngressClass is the ingress controller's class (nginx, traefik).
	IngressClass string
	// TLS asks the ingress for TLS (its certificate from cert-manager or the controller's default).
	TLS bool
	// StorageClass is the volumes' class ("" for the cluster's default).
	StorageClass string
	// ExtraValues is a values file of the person's own, applied after the installer's
	// (an external database, resources, node selectors).
	ExtraValues string
	// Runner : a Runner alone, the chart's runner mode (runner.enabled), no app nor database
	Runner *RunnerOptions
	// Builder : the RTE builder alone, the chart's builder mode (builder.enabled), no app nor
	// database ; its answers are a Runner's (the app, its name, the join token, the token),
	// its token and its volume under builder (builder.token, builder.storage)
	Builder *RunnerOptions
}

// RunnerOptions are the answers of a Runner on Kubernetes : an RTE alone that dials its app.
// A builder, which dials its app the same way, takes the same answers.
type RunnerOptions struct {
	// AppURL is the app's address as people open it (https://forms.example.com).
	AppURL string
	// Name is its runner's name under Connections > Runners (a builder's under Connections >
	// Builders), the release's name.
	Name string
	// JoinToken approves it at once ; empty, it waits for an admin's approval.
	JoinToken string
	// Token is its RTE_TOKEN, made by the installer so its fingerprint can be said.
	Token string
	// TrustAppCert accepts the app's self-signed certificate (APP_TLS_VERIFY=0).
	TrustAppCert bool
}

// IngressClasses lists the cluster's ingress classes.
//
// Args:
//
//	ctx: the context, to cancel.
//
// Returns:
//
//	Their names; none when the cluster has none or cannot tell.
func IngressClasses(ctx context.Context) []string {
	out, err := system.Output(ctx, "", "kubectl", "get", "ingressclass", "-o", "jsonpath={.items[*].metadata.name}")
	if err != nil {
		return nil
	}
	return strings.Fields(out)
}

// StorageClasses lists the cluster's storage classes.
//
// Args:
//
//	ctx: the context, to cancel.
//
// Returns:
//
//	Their names; none when the cluster has none or cannot tell.
func StorageClasses(ctx context.Context) []string {
	out, err := system.Output(ctx, "", "kubectl", "get", "storageclass", "-o", "jsonpath={.items[*].metadata.name}")
	if err != nil {
		return nil
	}
	return strings.Fields(out)
}

// values are the chart values the installer sets: secrets made by the chart (and kept on
// upgrades), the ingress, and volumes any cluster offers (ReadWriteOnce, one replica).
//
// Args:
//
//	o: the answers.
//
// Returns:
//
//	The values, as a values file (maps of strings and booleans: YAML always writes them).
func values(o Options) []byte {
	storage := func() map[string]any {
		m := map[string]any{"accessMode": "ReadWriteOnce"}
		if o.StorageClass != "" {
			m["className"] = o.StorageClass
		}
		return m
	}
	// a Runner (runner.enabled) or a builder (builder.enabled) : the app it dials, its name,
	// its join token and the trust of the app's certificate under its own key
	agent := func(r *RunnerOptions) map[string]any {
		m := map[string]any{"enabled": true, "appUrl": r.AppURL, "name": r.Name, "appTlsVerify": !r.TrustAppCert}
		if r.JoinToken != "" {
			m["joinToken"] = r.JoinToken
		}
		return m
	}
	if r := o.Runner; r != nil {
		v := map[string]any{
			"runner":       agent(r),
			"applications": map[string]any{"rte": map[string]any{"token": r.Token}},
			"storages":     map[string]any{"server": storage()},
		}
		head := []byte("# Chart values written by the AnsibleForms installer for a Runner; the upgrades apply them again.\n")
		body, _ := yaml.Marshal(v)
		return append(head, body...)
	}
	if r := o.Builder; r != nil {
		// its token and its volume (its spool and BuildKit's cache) are the builder mode's own
		b := agent(r)
		b["token"], b["storage"] = r.Token, storage()
		head := []byte("# Chart values written by the AnsibleForms installer for an RTE builder; the upgrades apply them again.\n")
		body, _ := yaml.Marshal(map[string]any{"builder": b})
		return append(head, body...)
	}
	v := map[string]any{
		"secrets": map[string]any{"generate": true},
		"ingress": map[string]any{
			"enabled":   true,
			"hostname":  o.Hostname,
			"className": o.IngressClass,
			"tls":       map[string]any{"enabled": o.TLS},
		},
		"storages": map[string]any{"mysql": storage(), "server": storage()},
	}
	head := []byte("# Chart values written by the AnsibleForms installer; the upgrades apply them again.\n")
	body, _ := yaml.Marshal(v)
	return append(head, body...)
}

// valuesPath is where the installer keeps an installation's values file, next to its state.
//
// Args:
//
//	release: the Helm release.
//
// Returns:
//
//	The path.
func valuesPath(release string) string {
	return filepath.Join(filepath.Dir(state.Path()), release+"-values.yaml")
}

// ExtraFile is a values file of the person's own as the state keeps it : its absolute path,
// so an upgrade run from another folder still finds it.
//
// Args:
//
//	path: the file, as given with --values ("" for none).
//
// Returns:
//
//	Its absolute path ("" for none).
func ExtraFile(path string) string {
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return path
}

// helmArgs are the arguments of a helm upgrade --install at a version : the installer's
// values, then the person's own (st.ExtraValues), on an install and on every upgrade, as
// helm upgrade keeps no values of before.
//
// Args:
//
//	st: the installation.
//	version: the chart's version.
//
// Returns:
//
//	The arguments.
func helmArgs(st *state.State, version string) []string {
	args := []string{
		"upgrade", "--install", st.Release, chart(), "--version", version,
		"--namespace", st.Namespace, "--create-namespace",
		"--values", st.ValuesFile, "--wait", "--timeout", "15m",
	}
	if st.ExtraValues != "" {
		args = append(args, "--values", st.ExtraValues)
	}
	// the MySQL a rollback kept, for a chart whose own cannot start on its files (mysql.go)
	if image := pinnedMySQL(st, version); image != "" {
		args = append(args, "--set", "containers.mysql.image="+image)
	}
	return args
}

// Install installs the chart and waits until its pods are ready.
//
// Args:
//
//	ctx: the context, to cancel.
//	o: the answers.
//
// Returns:
//
//	The installation's state (saved).
//
// Errors:
//
//	When helm fails (a chart version not published yet included).
func Install(ctx context.Context, o Options) (*state.State, error) {
	st := &state.State{
		Mode: state.Kubernetes, Role: "controller", Version: o.Version,
		Namespace: o.Namespace, Release: o.Release, ValuesFile: valuesPath(o.Release), ExtraValues: ExtraFile(o.ExtraValues),
		InstalledAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	scheme := "https"
	if !o.TLS {
		scheme = "http"
	}
	st.URL = scheme + "://" + o.Hostname
	if o.Runner != nil {
		// a Runner serves nothing : its address is the app's it dials
		st.Role, st.URL = "runner", o.Runner.AppURL
	}
	if o.Builder != nil {
		// nor does a builder
		st.Role, st.URL = "builder", o.Builder.AppURL
	}
	// what an uninstall that kept the data left : picked up again, a Runner's or a builder's
	// token with it, which the app approved it with
	if left := Kept(ctx, o.Namespace, o.Release); len(left) > 0 {
		ui.Done(i18n.T("kube.reusingKept", "release", o.Release, "namespace", o.Namespace, "items", strings.Join(left, ", ")))
		if token := keptToken(ctx, o.Namespace, o.Release); token != "" {
			for _, r := range []*RunnerOptions{o.Runner, o.Builder} {
				if r != nil {
					r.Token = token
				}
			}
		}
	}
	// a builder's own rootless BuildKit runs only in a namespace that admits privileged pods
	if o.Builder != nil && !buildkitElsewhere(st.ExtraValues) {
		if err := allowPrivileged(ctx, o.Namespace); err != nil {
			return nil, err
		}
	}
	data := values(o)
	if err := os.MkdirAll(filepath.Dir(st.ValuesFile), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(st.ValuesFile, data, 0o600); err != nil {
		return nil, err
	}
	ui.Step(i18n.T("kube.installing", "release", o.Release, "namespace", o.Namespace))
	if err := system.Run(ctx, "", "helm", helmArgs(st, o.Version)...); err != nil {
		return nil, chartHint(err, o.Version)
	}
	return st, st.Save()
}

// selector selects what the chart made for a release (its app.kubernetes.io/instance label).
//
// Args:
//
//	release: the Helm release.
//
// Returns:
//
//	The label selector.
func selector(release string) string {
	return "app.kubernetes.io/instance=" + release
}

// Kept lists the volumes and Secrets of a release in its namespace : after an uninstall that
// kept the data, what the chart annotated helm.sh/resource-policy: keep (its PVCs, its
// <release>-keys Secret and a generated <release>-secrets).
//
// Args:
//
//	ctx: the context, to cancel.
//	namespace: the namespace.
//	release: the Helm release.
//
// Returns:
//
//	Their names as kubectl gives them (persistentvolumeclaim/af-mysql-pvc) ; none when there
//	are none or kubectl cannot tell.
func Kept(ctx context.Context, namespace, release string) []string {
	out, err := system.Output(ctx, "", "kubectl", "-n", namespace, "get", "pvc,secret", "-l", selector(release), "-o", "name")
	if err != nil {
		return nil
	}
	return strings.Fields(out)
}

// keptToken reads the RTE_TOKEN a Runner or a builder kept in its <release>-keys Secret : the
// app knows it by that token, so a reinstall over the kept data signs in with it again.
//
// Args:
//
//	ctx: the context, to cancel.
//	namespace: the namespace.
//	release: the Helm release.
//
// Returns:
//
//	The token ; "" when there is none, or one shorter than the 16 characters it needs.
func keptToken(ctx context.Context, namespace, release string) string {
	out, err := system.Output(ctx, "", "kubectl", "-n", namespace, "get", "secret", release+"-keys", "--ignore-not-found", "-o", "jsonpath={.data.RTE_TOKEN}")
	if err != nil {
		return ""
	}
	token, err := base64.StdEncoding.DecodeString(out)
	if err != nil || len(token) < 16 {
		return ""
	}
	return string(token)
}

// buildkitElsewhere tells whether the person's own values file names a BuildKit for the builder
// (builder.buildkitHost) : the builder then starts none of its own, and its pod runs as the
// restricted Pod Security Standard asks.
//
// Args:
//
//	path: the values file ("" for none).
//
// Returns:
//
//	True when it sets builder.buildkitHost.
func buildkitElsewhere(path string) bool {
	if path == "" {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var v struct {
		Builder struct {
			BuildkitHost string `yaml:"buildkitHost"`
		} `yaml:"builder"`
	}
	if yaml.Unmarshal(data, &v) != nil {
		return false
	}
	return strings.TrimSpace(v.Builder.BuildkitHost) != ""
}

// podSecurity are the Pod Security labels a builder's namespace gets : enforce, and audit and
// warn alike, so nothing warns of the pod it admits.
var podSecurity = []string{"enforce", "audit", "warn"}

// allowPrivileged makes the namespace of a builder admit its pod, which runs seccomp and
// AppArmor unconfined for its rootless BuildKit : the namespace is created when missing, and
// labelled pod-security.kubernetes.io/enforce=privileged (audit and warn too) unless it is.
//
// Args:
//
//	ctx: the context, to cancel.
//	namespace: the namespace.
//
// Errors:
//
//	When the namespace cannot be created or labelled, with the commands an admin runs.
func allowPrivileged(ctx context.Context, namespace string) error {
	labels := make([]string, 0, len(podSecurity))
	for _, l := range podSecurity {
		labels = append(labels, "pod-security.kubernetes.io/"+l+"=privileged")
	}
	command := "kubectl label namespace " + namespace + " --overwrite " + strings.Join(labels, " ")
	out, err := system.Output(ctx, "", "kubectl", "get", "namespace", namespace, "--ignore-not-found", "-o", "json")
	if err == nil && out == "" {
		ui.Step(i18n.T("kube.creatingNamespace", "namespace", namespace))
		if err := system.Run(ctx, "", "kubectl", "create", "namespace", namespace); err != nil {
			return errors.New(i18n.T("kube.namespaceFailed", "namespace", namespace, "error", err,
				"command", "kubectl create namespace "+namespace+" && "+command))
		}
	}
	var ns struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	if err == nil && json.Unmarshal([]byte(out), &ns) == nil && ns.Metadata.Labels["pod-security.kubernetes.io/enforce"] == "privileged" {
		return nil
	}
	ui.Step(i18n.T("kube.podSecurity", "namespace", namespace))
	if err := system.Run(ctx, "", "kubectl", append([]string{"label", "namespace", namespace, "--overwrite"}, labels...)...); err != nil {
		return errors.New(i18n.T("kube.podSecurityFailed", "namespace", namespace, "error", err, "command", command))
	}
	return nil
}

// Adopt takes over a release the installer did not install: the values it runs with now
// (helm get values) become its values file, which the upgrades apply again.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation found (its ValuesFile set here; saved by the caller).
//
// Errors:
//
//	When helm cannot tell its values or the file cannot be written.
func Adopt(ctx context.Context, st *state.State) error {
	st.ValuesFile = valuesPath(st.Release)
	ui.Step(i18n.T("kube.adoptValues", "release", st.Release, "file", st.ValuesFile))
	out, err := releaseValues(ctx, st)
	if err != nil {
		return err
	}
	head := "# Chart values of the release as the installer found it; the upgrades apply them again.\n"
	if err := os.MkdirAll(filepath.Dir(st.ValuesFile), 0o700); err != nil {
		return err
	}
	return os.WriteFile(st.ValuesFile, []byte(head+out+"\n"), 0o600)
}

// releaseValues are the values a release was given (helm get values), without the chart's own.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//
// Returns:
//
//	The values, as YAML.
//
// Errors:
//
//	When helm cannot tell them.
func releaseValues(ctx context.Context, st *state.State) (string, error) {
	out, err := system.Output(ctx, "", "helm", "get", "values", st.Release, "--namespace", st.Namespace, "--output", "yaml")
	if err != nil {
		return "", err
	}
	if out == "" || out == "null" {
		out = "{}"
	}
	return out, nil
}

// chartHint explains a chart version that is not there yet: the chart follows each app
// release a little later (its own pull request and tests).
//
// Args:
//
//	err: helm's error.
//	version: the version asked for.
//
// Returns:
//
//	The error, with the hint when it fits.
func chartHint(err error, version string) error {
	if strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "manifest unknown") {
		return fmt.Errorf("%w\n%s", err, i18n.T("kube.chartNotYet", "version", version))
	}
	return err
}

// mysqlDeploy is the chart's MySQL Deployment of a release.
//
// Args:
//
//	st: the installation.
//
// Returns:
//
//	Its name, as kubectl names it.
func mysqlDeploy(st *state.State) string {
	return "deploy/" + st.Release + "-mysql"
}

// the dump and the restore, inside the MySQL pod (its root password is in its environment) ;
// the dump without the GTID state, which a restore into the same MySQL refuses
const (
	dumpScript    = `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysqldump -uroot --single-transaction --routines --triggers --set-gtid-purged=OFF --add-drop-database --databases AnsibleForms`
	restoreScript = `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot`
)

// backupPath names a file of a release's backups, next to the state, and makes their folder.
//
// Args:
//
//	st: the installation.
//	ext: the file's extension (sql).
//
// Returns:
//
//	The file's path (<release>-<version>-<time>.<ext>).
//
// Errors:
//
//	When the folder cannot be made.
func backupPath(st *state.State, ext string) (string, error) {
	dir := filepath.Join(filepath.Dir(state.Path()), "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return filepath.Join(dir, fmt.Sprintf("%s-%s-%s.%s", st.Release, st.Version, time.Now().Format("20060102-150405"), ext)), nil
}

// Backup dumps the database of the chart's MySQL into a file on this machine.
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
//	When the dump fails (an external database is backed up by its own means).
func Backup(ctx context.Context, st *state.State) (string, error) {
	dump, err := backupPath(st, "sql")
	if err != nil {
		return "", err
	}
	ui.Step(i18n.T("compose.dumping"))
	if err := system.ToFile(ctx, "", dump, "kubectl", "-n", st.Namespace, "exec", mysqlDeploy(st), "--", "sh", "-c", dumpScript); err != nil {
		return "", errors.New(i18n.T("kube.backupFailed", "error", err))
	}
	return dump, nil
}

// ExternalDatabase tells whether a release uses a database of the person's own: mysql.enabled is
// false in its values, and the chart then runs no MySQL the installer could back up.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//
// Returns:
//
//	True for an external database; always false for a Runner and a builder, which have none.
//
// Errors:
//
//	When helm cannot tell the release's values.
func ExternalDatabase(ctx context.Context, st *state.State) (bool, error) {
	if !hasDatabase(st) {
		return false, nil
	}
	// --all : the chart's defaults too, as most releases do not set mysql.enabled
	out, err := system.Output(ctx, "", "helm", "get", "values", st.Release, "--namespace", st.Namespace, "--all", "--output", "json")
	if err != nil {
		return false, err
	}
	var v struct {
		MySQL struct {
			Enabled *bool `json:"enabled"`
		} `json:"mysql"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return false, fmt.Errorf("helm get values %s: %w", st.Release, err)
	}
	return v.MySQL.Enabled != nil && !*v.MySQL.Enabled, nil
}

// hasDatabase tells whether an installation is a controller: a Runner and a builder have no
// database, their controller holds the data.
//
// Args:
//
//	st: the installation.
//
// Returns:
//
//	True for a controller.
func hasDatabase(st *state.State) bool {
	return st.Role != "runner" && st.Role != "builder"
}

// revision is the number of a release's newest revision, a failed one too.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//
// Returns:
//
//	The revision, 0 when helm cannot tell.
func revision(ctx context.Context, st *state.State) int {
	out, err := system.Output(ctx, "", "helm", "status", st.Release, "--namespace", st.Namespace, "--output", "json")
	if err != nil {
		return 0
	}
	var r struct {
		Version int `json:"version"`
	}
	_ = json.Unmarshal([]byte(out), &r)
	return r.Version
}

// serverDeploy is the chart's app Deployment of a release.
//
// Args:
//
//	st: the installation.
//
// Returns:
//
//	Its name, as kubectl names it.
func serverDeploy(st *state.State) string {
	return "deploy/" + st.Release + "-server"
}

// dataShell runs a script in the app's data folder, in its pod: its volume is reached nowhere
// else.
//
// Args:
//
//	st: the installation.
//
// Returns:
//
//	The shell.
func dataShell(st *state.State) compose.DataShell {
	return func(script string, args ...string) (string, string, []string) {
		return "", "kubectl", append([]string{"-n", st.Namespace, "exec", "-i", serverDeploy(st), "-c", "server", "--",
			"sh", "-c", "cd /app/dist/persistent || exit 1\n" + script, "sh"}, args...)
	}
}

// Undo is what a failed upgrade needs to go back: the version, the release's revision (0 when
// helm could not tell it), the dump before it ("" for an external database, a Runner and a
// builder) and, for an upgrade that crosses 7.11.0, the config.yaml before it (nil : it does not).
// For an upgrade that moves the chart's MySQL to a newer line (mysql.go), that MySQL's image and
// the values of before ("" : it does not).
type Undo struct {
	Version  string
	Revision int
	Dump     string
	Config   *compose.SavedConfig
	MySQLTo  string
	Values   string
}

// Upgrade moves the release to another chart version (the app's), after a backup of a
// controller's database (a Runner and a builder have none: their controller holds the data),
// with the installer's values and the person's own values file again.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation (saved with the new version).
//	to: the version.
//	external: the database is the person's own (ExternalDatabase): they backed it up, no dump.
//
// Returns:
//
//	What Rollback needs, nil when it failed before the release changed.
//
// Errors:
//
//	When the chart's MySQL is not ready for the new one (Prepare), or the backup or helm fails.
func Upgrade(ctx context.Context, st *state.State, to string, external bool) (*Undo, error) {
	undo := &Undo{Version: st.Version}
	// asked again : a database user put on mysql_native_password since the review stops it here
	prep, err := Prepare(ctx, st, to)
	if err != nil {
		return nil, err
	}
	if err := prep.Check(); err != nil {
		return nil, err
	}
	if hasDatabase(st) && !external {
		if undo.Dump, err = Backup(ctx, st); err != nil {
			return nil, err
		}
		ui.Done(i18n.T("compose.backedUp", "file", undo.Dump))
		if prep.MySQLTo != "" {
			values, err := releaseValues(ctx, st)
			if err != nil {
				return nil, err
			}
			undo.MySQLTo, undo.Values = prep.MySQLTo, strings.TrimSuffix(undo.Dump, ".sql")+".values.yaml"
			if err := os.WriteFile(undo.Values, []byte(values+"\n"), 0o600); err != nil {
				return nil, err
			}
		}
	}
	// config.yaml, which 7.11.0 takes the roles, categories and constants out of ; it is in the
	// app's volume, also with an external database
	if hasDatabase(st) {
		dest, err := backupPath(st, "config.yaml")
		if err != nil {
			return nil, err
		}
		if undo.Config, err = compose.SaveConfig(ctx, dataShell(st), st.Version, to, "", dest); err != nil {
			return nil, err
		}
	}
	undo.Revision = revision(ctx, st)
	ui.Step(i18n.T("kube.upgrading", "release", st.Release, "version", to))
	if err := system.Run(ctx, "", "helm", helmArgs(st, to)...); err != nil {
		// no new revision (a chart not published yet, values the chart refuses) : the release
		// is as it was, and a rollback would take it to the revision before
		if undo.Revision != 0 && revision(ctx, st) == undo.Revision {
			undo = nil
		}
		return undo, chartHint(err, to)
	}
	st.Version = to
	st.UpdatedAt = time.Now().UTC()
	return undo, st.Save()
}

// Rollback goes back to the release's revision before the upgrade, puts back the config.yaml of
// before 7.11.0 and loads the dump, both made then. Once a newer MySQL started, it stays
// (rollbackMySQL).
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//	undo: what Upgrade kept.
//
// Errors:
//
//	When a step fails.
func Rollback(ctx context.Context, st *state.State, undo *Undo) error {
	ui.Step(i18n.T("compose.rollingBack", "version", undo.Version))
	dump := undo.Dump
	if undo.MySQLTo != "" && mysqlStarted(ctx, st, undo.MySQLTo) {
		// loads the dump itself, before the previous version starts
		if err := rollbackMySQL(ctx, st, undo); err != nil {
			return err
		}
		dump = ""
	} else {
		args := []string{"rollback", st.Release}
		if undo.Revision != 0 {
			args = append(args, strconv.Itoa(undo.Revision))
		}
		if err := system.Run(ctx, "", "helm", append(args, "--namespace", st.Namespace, "--wait", "--timeout", "15m")...); err != nil {
			return err
		}
	}
	// in the previous version's pod : the new one's may not run at all, which is why it goes
	undo.Config.Restore(ctx, dataShell(st))
	if dump != "" {
		ui.Step(i18n.T("compose.restoring", "file", dump))
		if err := system.FromFile(ctx, "", dump, "kubectl", "-n", st.Namespace, "exec", "-i", mysqlDeploy(st), "--", "sh", "-c", restoreScript); err != nil {
			return err
		}
	}
	// started again on the data put back
	if dump != "" || undo.Config != nil {
		_ = system.Run(ctx, "", "kubectl", "-n", st.Namespace, "rollout", "restart", serverDeploy(st))
	}
	st.Version = undo.Version
	return st.Save()
}

// Status shows the release and its pods.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//
// Errors:
//
//	When helm cannot tell.
func Status(ctx context.Context, st *state.State) error {
	if err := system.Run(ctx, "", "helm", "status", st.Release, "--namespace", st.Namespace); err != nil {
		return err
	}
	return system.Run(ctx, "", "kubectl", "-n", st.Namespace, "get", "pods", "-l", "app.kubernetes.io/instance="+st.Release)
}

// Uninstall removes the release. The chart keeps its volumes and the Secrets of its keys
// (helm.sh/resource-policy: keep), which is what keeping the data relies on : what stayed is
// said, with the command that deletes it, and installing the release again picks it up.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//	purge: also delete the namespace, and everything kept in it with it.
//
// Errors:
//
//	When helm fails.
func Uninstall(ctx context.Context, st *state.State, purge bool) error {
	if err := system.Run(ctx, "", "helm", "uninstall", st.Release, "--namespace", st.Namespace, "--wait"); err != nil {
		return err
	}
	if purge {
		ui.Step(i18n.T("kube.deletingNamespace", "namespace", st.Namespace))
		if err := system.Run(ctx, "", "kubectl", "delete", "namespace", st.Namespace, "--wait"); err != nil {
			return err
		}
	} else if left := Kept(ctx, st.Namespace, st.Release); len(left) > 0 {
		ui.Done(i18n.T("kube.kept", "namespace", st.Namespace, "items", strings.Join(left, ", ")))
		ui.Muted(i18n.T("kube.keptDelete", "command", "kubectl delete pvc,secret -l "+selector(st.Release)+" -n "+st.Namespace))
	}
	_ = os.Remove(st.ValuesFile)
	return state.Remove()
}
