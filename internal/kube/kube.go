// Package kube installs, upgrades and backs up AnsibleForms on Kubernetes with its Helm
// chart (ansibleforms/helm-charts), through the helm and kubectl commands.
package kube

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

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
	out, err := system.Output(ctx, "", "helm", "get", "values", st.Release, "--namespace", st.Namespace, "--output", "yaml")
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) == "" || strings.TrimSpace(out) == "null" {
		out = "{}"
	}
	head := "# Chart values of the release as the installer found it; the upgrades apply them again.\n"
	if err := os.MkdirAll(filepath.Dir(st.ValuesFile), 0o700); err != nil {
		return err
	}
	return os.WriteFile(st.ValuesFile, []byte(head+out+"\n"), 0o600)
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

// the dump and the restore, inside the MySQL pod (its root password is in its environment)
const (
	dumpScript    = `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysqldump -uroot --single-transaction --routines --triggers --add-drop-database --databases AnsibleForms`
	restoreScript = `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot`
)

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
	dir := filepath.Join(filepath.Dir(state.Path()), "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dump := filepath.Join(dir, fmt.Sprintf("%s-%s-%s.sql", st.Release, st.Version, time.Now().Format("20060102-150405")))
	ui.Step(i18n.T("compose.dumping"))
	if err := system.ToFile(ctx, "", dump, "kubectl", "-n", st.Namespace, "exec", mysqlDeploy(st), "--", "sh", "-c", dumpScript); err != nil {
		return "", errors.New(i18n.T("kube.backupFailed", "error", err))
	}
	return dump, nil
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
//
// Returns:
//
//	The dump made before, for Rollback ("" when none could be made and the person went on).
//
// Errors:
//
//	When helm fails.
func Upgrade(ctx context.Context, st *state.State, to string) (string, error) {
	dump := ""
	if st.Role != "runner" && st.Role != "builder" {
		var err error
		if dump, err = Backup(ctx, st); err != nil {
			return "", err
		}
		ui.Done(i18n.T("compose.backedUp", "file", dump))
	}
	ui.Step(i18n.T("kube.upgrading", "release", st.Release, "version", to))
	if err := system.Run(ctx, "", "helm", helmArgs(st, to)...); err != nil {
		return dump, chartHint(err, to)
	}
	st.Version = to
	st.UpdatedAt = time.Now().UTC()
	return dump, st.Save()
}

// Rollback goes back to the release's previous revision and loads the dump made before the
// upgrade.
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//	previous: the version before.
//	dump: the dump made before the upgrade.
//
// Errors:
//
//	When a step fails.
func Rollback(ctx context.Context, st *state.State, previous, dump string) error {
	ui.Step(i18n.T("compose.rollingBack", "version", previous))
	if err := system.Run(ctx, "", "helm", "rollback", st.Release, "--namespace", st.Namespace, "--wait", "--timeout", "15m"); err != nil {
		return err
	}
	if dump != "" {
		ui.Step(i18n.T("compose.restoring", "file", dump))
		if err := system.FromFile(ctx, "", dump, "kubectl", "-n", st.Namespace, "exec", "-i", mysqlDeploy(st), "--", "sh", "-c", restoreScript); err != nil {
			return err
		}
		_ = system.Run(ctx, "", "kubectl", "-n", st.Namespace, "rollout", "restart", "deploy/"+st.Release+"-server")
	}
	st.Version = previous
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

// Uninstall removes the release; the chart keeps its Secret (and the volumes stay unless the
// namespace goes too).
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation.
//	purge: also delete the namespace (volumes and the kept Secret with it).
//
// Errors:
//
//	When helm fails.
func Uninstall(ctx context.Context, st *state.State, purge bool) error {
	if err := system.Run(ctx, "", "helm", "uninstall", st.Release, "--namespace", st.Namespace, "--wait"); err != nil {
		return err
	}
	if purge {
		if err := system.Run(ctx, "", "kubectl", "delete", "namespace", st.Namespace, "--wait"); err != nil {
			return err
		}
	}
	_ = os.Remove(st.ValuesFile)
	return state.Remove()
}
