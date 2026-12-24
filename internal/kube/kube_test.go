package kube

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ansibleforms/installer/internal/fakebin"
	"github.com/ansibleforms/installer/internal/state"
	"gopkg.in/yaml.v3"
)

// TestValuesRunner checks a Runner's values : the chart's runner mode with the app it dials,
// its name, its token and its join token, its volume, and nothing of the app (no ingress).
func TestValuesRunner(t *testing.T) {
	data := values(Options{StorageClass: "fast", Runner: &RunnerOptions{
		AppURL: "https://forms.example.com", Name: "dc2-runner", JoinToken: "afj_x", Token: "t0123456789abcdef", TrustAppCert: true,
	}})
	var v map[string]any
	if err := yaml.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	r := v["runner"].(map[string]any)
	if r["enabled"] != true || r["appUrl"] != "https://forms.example.com" || r["name"] != "dc2-runner" || r["joinToken"] != "afj_x" || r["appTlsVerify"] != false {
		t.Fatalf("runner values = %v", r)
	}
	if tok := v["applications"].(map[string]any)["rte"].(map[string]any)["token"]; tok != "t0123456789abcdef" {
		t.Fatalf("rte token = %v", tok)
	}
	if v["storages"].(map[string]any)["server"].(map[string]any)["className"] != "fast" {
		t.Fatalf("storages = %v", v["storages"])
	}
	if _, ok := v["ingress"]; ok || !strings.Contains(string(data), "for a Runner") {
		t.Fatalf("a Runner has no ingress: %s", data)
	}
}

// ─── the cluster, faked ───────────────────────────────────────────────────────

// cluster fakes helm and kubectl, and keeps the state in a folder of the test's own.
//
// Args:
//
//	t: the test.
//
// Returns:
//
//	The fake programs.
func cluster(t *testing.T) *fakebin.Bin {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("as root the state is /etc/ansibleforms/installer.json")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	b := fakebin.New(t)
	b.Add(t, "helm", "")
	b.Add(t, "kubectl", "")
	return b
}

// TestClasses checks the ingress and storage classes listed, and none when kubectl fails.
func TestClasses(t *testing.T) {
	b := cluster(t)
	b.Add(t, "kubectl", `echo "nginx traefik"`)
	ctx := context.Background()
	if got := IngressClasses(ctx); strings.Join(got, ",") != "nginx,traefik" {
		t.Errorf("ingress %v", got)
	}
	if got := StorageClasses(ctx); len(got) != 2 {
		t.Errorf("storage %v", got)
	}
	b.Add(t, "kubectl", "exit 1")
	if IngressClasses(ctx) != nil || StorageClasses(ctx) != nil {
		t.Error("kubectl failed")
	}
}

// TestValuesController checks a controller's values: secrets made by the chart, the ingress
// and its TLS, and the default storage class.
func TestValuesController(t *testing.T) {
	var v map[string]any
	if err := yaml.Unmarshal(values(Options{Hostname: "forms.example.com", IngressClass: "nginx", TLS: true}), &v); err != nil {
		t.Fatal(err)
	}
	in := v["ingress"].(map[string]any)
	if in["hostname"] != "forms.example.com" || in["tls"].(map[string]any)["enabled"] != true {
		t.Errorf("ingress %v", in)
	}
	if _, ok := v["storages"].(map[string]any)["mysql"].(map[string]any)["className"]; ok {
		t.Error("a class set without one")
	}
}

// TestInstall checks a controller and a Runner installed with helm, their values file and
// state written, and a chart not published yet explained.
func TestInstall(t *testing.T) {
	b := cluster(t)
	ctx := context.Background()
	st, err := Install(ctx, Options{Version: "7.3.0", Namespace: "forms", Release: "af", Hostname: "forms.example.com", ExtraValues: "/x.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	if st.URL != "http://forms.example.com" || !b.Called("helm upgrade --install af "+Chart+" --version 7.3.0") || !b.Called("helm upgrade --install af "+Chart+" --version 7.3.0 --namespace forms --create-namespace --values "+st.ValuesFile+" --wait --timeout 15m --values /x.yaml") {
		t.Errorf("state %+v, calls %q", st, b.Calls())
	}
	if saved, err := state.Load(); err != nil || saved.ExtraValues != "/x.yaml" {
		t.Errorf("state not saved with its values file: %+v, %v", saved, err)
	}
	r, err := Install(ctx, Options{Version: "7.3.0", Namespace: "r", Release: "r", TLS: true, Runner: &RunnerOptions{AppURL: "https://app"}})
	if err != nil || r.Role != "runner" || r.URL != "https://app" {
		t.Errorf("runner %+v, %v", r, err)
	}
	b.Add(t, "helm", "echo 'Error: manifest unknown' >&2; exit 1")
	if _, err := Install(ctx, Options{Version: "9.9.9", Namespace: "f", Release: "f"}); err == nil || !strings.Contains(err.Error(), "9.9.9") {
		t.Errorf("no chart yet: %v", err)
	}
}

// TestInstallChart checks AF_CHART naming the chart installed from (a chart folder), and the
// published one without it.
func TestInstallChart(t *testing.T) {
	b := cluster(t)
	t.Setenv("AF_CHART", "/src/helm-charts/charts/ansibleforms")
	if _, err := Install(context.Background(), Options{Version: "7.8.0", Namespace: "b", Release: "b", Builder: &RunnerOptions{AppURL: "https://app"}}); err != nil {
		t.Fatal(err)
	}
	if !b.Called("helm upgrade --install b /src/helm-charts/charts/ansibleforms --version 7.8.0") {
		t.Errorf("calls %q", b.Calls())
	}
	t.Setenv("AF_CHART", "")
	if chart() != Chart {
		t.Errorf("chart() = %q without AF_CHART", chart())
	}
}

// TestInstallUnwritable checks a values file that cannot be written, and its folder.
func TestInstallUnwritable(t *testing.T) {
	cluster(t)
	ctx := context.Background()
	dir := filepath.Dir(state.Path())
	if err := os.MkdirAll(filepath.Join(dir, "af-values.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(ctx, Options{Release: "af"}); err == nil {
		t.Error("a values file that is a folder")
	}
	file := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(file, nil, 0o600)
	t.Setenv("XDG_CONFIG_HOME", file)
	if _, err := Install(ctx, Options{Release: "af"}); err == nil {
		t.Error("a folder under a file")
	}
	if err := Adopt(ctx, &state.State{Release: "af"}); err == nil {
		t.Error("adopt: a folder under a file")
	}
}

// TestAdopt checks the values the release runs with written down, {} for none, and helm's
// failure.
func TestAdopt(t *testing.T) {
	b := cluster(t)
	ctx := context.Background()
	b.Add(t, "helm", `echo "ingress: {enabled: true}"`)
	st := &state.State{Release: "af", Namespace: "forms"}
	if err := Adopt(ctx, st); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(st.ValuesFile)
	if !strings.Contains(string(data), "ingress: {enabled: true}") {
		t.Errorf("values %s", data)
	}
	b.Add(t, "helm", "echo null")
	if err := Adopt(ctx, st); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(st.ValuesFile); !strings.HasSuffix(string(data), "{}\n") {
		t.Errorf("no values %s", data)
	}
	b.Add(t, "helm", "exit 1")
	if err := Adopt(ctx, st); err == nil {
		t.Error("helm failed")
	}
}

// TestChartHint checks the hint only for a chart that is not there.
func TestChartHint(t *testing.T) {
	plain := errors.New("timed out")
	if chartHint(plain, "7.3.0") != plain {
		t.Error("another error got the hint")
	}
	if err := chartHint(errors.New("chart not found"), "7.3.0"); !errors.Is(err, err) || !strings.Contains(err.Error(), "7.3.0") {
		t.Errorf("hint %v", err)
	}
}

// TestUpgradeExtraValues checks the person's own values file applied again by an upgrade,
// after the installer's, and none when there is none.
func TestUpgradeExtraValues(t *testing.T) {
	b := cluster(t)
	st := &state.State{Role: "builder", Release: "b", Namespace: "b", ValuesFile: "/v.yaml", ExtraValues: "/mine.yaml", Version: "7.7.0"}
	if _, err := Upgrade(context.Background(), st, "7.8.0", false); err != nil {
		t.Fatal(err)
	}
	if !b.Called("helm upgrade --install b " + Chart + " --version 7.8.0 --namespace b --create-namespace --values /v.yaml --wait --timeout 15m --values /mine.yaml") {
		t.Errorf("calls %q", b.Calls())
	}
}

// TestExtraFile checks a values file kept as its absolute path, and none kept as none.
func TestExtraFile(t *testing.T) {
	wd, _ := os.Getwd()
	if got := ExtraFile("mine.yaml"); got != filepath.Join(wd, "mine.yaml") {
		t.Errorf("relative: %q", got)
	}
	if ExtraFile("/a/b.yaml") != "/a/b.yaml" || ExtraFile("") != "" {
		t.Error("absolute or none")
	}
}

// helmRevisions is a fake helm whose release is at revision 4, and at 5 once an upgrade started ;
// the upgrade fails when UPGRADE is "started" (a new revision) or "refused" (none), and the
// rollback with ROLLBACK=fail.
func helmRevisions(t *testing.T, b *fakebin.Bin) {
	t.Setenv("REV", filepath.Join(t.TempDir(), "rev"))
	b.Add(t, "helm", `case "$1 ${UPGRADE:-}" in
status*) if [ -e "$REV" ]; then echo '{"version":5}'; else echo '{"version":4}'; fi ;;
"upgrade refused") echo "Error: chart not found" >&2; exit 1 ;;
"upgrade started") echo > "$REV"; echo "Error: timed out" >&2; exit 1 ;;
rollback*) [ "${ROLLBACK:-}" != fail ] ;;
esac`)
}

// TestBackupUpgradeRollback checks the dump, the upgrade that makes one first, the rollback to
// the revision before that loads it, and each failure : nothing to roll back when the release
// did not change.
func TestBackupUpgradeRollback(t *testing.T) {
	b := cluster(t)
	ctx := context.Background()
	b.Add(t, "kubectl", `case "$*" in *mysqldump*) echo "-- dump" ;; esac`)
	helmRevisions(t, b)
	st := &state.State{Release: "af", Namespace: "forms", Version: "7.2.0"}
	undo, err := Upgrade(ctx, st, "7.3.0", false)
	if err != nil || st.Version != "7.3.0" || !strings.HasPrefix(filepath.Base(undo.Dump), "af-7.2.0-") || undo.Version != "7.2.0" || undo.Revision != 4 {
		t.Fatalf("upgrade %+v, %v", undo, err)
	}
	if err := Rollback(ctx, st, undo); err != nil || st.Version != "7.2.0" || !b.Called("helm rollback af 4 --namespace forms --wait") || !b.Called("kubectl -n forms rollout restart deploy/af-server") {
		t.Errorf("rollback %v, %q", err, b.Calls())
	}
	// failed before a new revision : as it was ; once started, rolled back
	t.Setenv("UPGRADE", "refused")
	if undo, err := Upgrade(ctx, st, "7.3.0", false); err == nil || undo != nil {
		t.Errorf("refused: %+v, %v", undo, err)
	}
	t.Setenv("UPGRADE", "started")
	if undo, err := Upgrade(ctx, st, "7.3.0", false); err == nil || undo == nil || undo.Revision != 4 || undo.Dump == "" {
		t.Errorf("started: %+v, %v", undo, err)
	}
	b.Add(t, "kubectl", `case "$*" in *"exec -i"*) exit 1 ;; esac`)
	if err := Rollback(ctx, st, undo); err == nil {
		t.Error("the restore failed")
	}
	t.Setenv("ROLLBACK", "fail")
	if err := Rollback(ctx, st, undo); err == nil {
		t.Error("helm rollback failed")
	}
	// a revision helm cannot tell : rolled back to the one before, as helm does by default
	b.Add(t, "helm", "exit 1")
	if undo, err := Upgrade(ctx, st, "7.3.0", false); err == nil || undo == nil || undo.Revision != 0 {
		t.Errorf("revision unknown: %+v, %v", undo, err)
	}
	b.Add(t, "helm", "")
	if err := Rollback(ctx, st, &Undo{Version: "7.2.0"}); err != nil || !b.Called("helm rollback af --namespace forms") {
		t.Errorf("rollback without a revision nor a dump: %v", err)
	}
	b.Add(t, "kubectl", `case "$*" in *mysqldump*) exit 1 ;; esac`)
	if undo, err := Upgrade(ctx, st, "7.3.0", false); err == nil || undo != nil {
		t.Errorf("the dump failed: %+v, %v", undo, err)
	}
	file := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(file, nil, 0o600)
	t.Setenv("XDG_CONFIG_HOME", file)
	if _, err := Backup(ctx, st); err == nil {
		t.Error("backups under a file")
	}
}

// TestExternalDatabase checks mysql.enabled read from the release's values, helm not asked for a
// Runner, values that cannot be read, and an upgrade that then makes no dump.
func TestExternalDatabase(t *testing.T) {
	b := cluster(t)
	ctx := context.Background()
	st := &state.State{Release: "af", Namespace: "forms", Version: "7.2.0", Role: "controller"}
	for out, want := range map[string]bool{`{"mysql":{"enabled":false}}`: true, `{"mysql":{"enabled":true}}`: false, `{}`: false} {
		b.Add(t, "helm", "echo '"+out+"'")
		if got, err := ExternalDatabase(ctx, st); err != nil || got != want {
			t.Errorf("%s: %v, %v", out, got, err)
		}
	}
	if !b.Called("helm get values af --namespace forms --all --output json") {
		t.Errorf("calls %q", b.Calls())
	}
	for _, body := range []string{"exit 1", "echo '{'"} {
		b.Add(t, "helm", body)
		if _, err := ExternalDatabase(ctx, st); err == nil {
			t.Errorf("%s: no error", body)
		}
	}
	if got, err := ExternalDatabase(ctx, &state.State{Role: "runner"}); err != nil || got {
		t.Errorf("a Runner: %v, %v", got, err)
	}
	b.Add(t, "helm", "")
	b.Add(t, "kubectl", `case "$*" in *mysqldump*) exit 1 ;; esac`)
	if undo, err := Upgrade(ctx, st, "7.3.0", true); err != nil || undo.Dump != "" || st.Version != "7.3.0" {
		t.Errorf("no dump: %+v, %v", undo, err)
	}
}

// TestUpgradeRollbackConfig checks an upgrade that crosses 7.11.0: config.yaml read from the
// app's pod before helm upgrades, and written back after the rollback, in the previous version's
// pod, the folders made since moved aside and the app started again ; one that cannot be saved
// stops the upgrade before the release changes.
func TestUpgradeRollbackConfig(t *testing.T) {
	b := cluster(t)
	ctx := context.Background()
	data := t.TempDir()
	t.Setenv("DATA", data)
	config := filepath.Join(data, "config.yaml")
	_ = os.WriteFile(config, []byte("roles:\n  - name: admin\n"), 0o644)
	// the pod's sh, on a folder of the test's own in place of the app's
	b.Add(t, "kubectl", `case "$*" in
*mysqldump*) echo "-- dump" ;;
*"-c server -- sh -c"*)
  while [ "$1" != "--" ]; do shift; done; shift 3
  script="cd $DATA${1#cd /app/dist/persistent}"; shift
  PATH=/bin:/usr/bin exec /bin/sh -c "$script" "$@" ;;
esac`)
	st := &state.State{Release: "af", Namespace: "forms", Version: "7.10.0"}
	undo, err := Upgrade(ctx, st, "7.13.0", false)
	if err != nil || undo.Config == nil || len(undo.Config.Made) != 3 || !strings.HasSuffix(undo.Config.File, ".config.yaml") {
		t.Fatalf("upgrade %+v, %v", undo, err)
	}
	// what 7.11.0 does on its first start
	_ = os.WriteFile(config, []byte("{}\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(data, "roles"), 0o755)
	if err := Rollback(ctx, st, undo); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(config); string(got) != "roles:\n  - name: admin\n" {
		t.Errorf("config.yaml %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(data, "roles*")); len(left) != 1 || !strings.Contains(left[0], "roles.7.13.0.") {
		t.Errorf("folders %v", left)
	}
	calls := strings.Join(b.Calls(), "\n")
	if i, j := strings.Index(calls, "helm rollback"), strings.LastIndex(calls, "-c server"); i < 0 || j < i || !strings.HasPrefix(b.Calls()[len(b.Calls())-1], "kubectl -n forms rollout restart deploy/af-server") {
		t.Errorf("calls %s", calls)
	}
	// an external database : no dump, config.yaml saved all the same
	if undo, err := Upgrade(ctx, &state.State{Release: "af", Namespace: "forms", Version: "7.10.0"}, "7.13.0", true); err != nil || undo.Dump != "" || undo.Config == nil || undo.Config.File == "" {
		t.Errorf("external: %+v, %v", undo, err)
	}
	b.Add(t, "helm", "exit 1")
	b.Add(t, "kubectl", `case "$*" in *"-c server"*) exit 1 ;; esac`)
	if undo, err := Upgrade(ctx, st, "7.13.0", false); err == nil || undo != nil {
		t.Errorf("not saved: %+v, %v", undo, err)
	}
	file := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(file, nil, 0o600)
	t.Setenv("XDG_CONFIG_HOME", file)
	if undo, err := Upgrade(ctx, st, "7.13.0", true); err == nil || undo != nil {
		t.Errorf("no folder for it: %+v, %v", undo, err)
	}
}

// TestStatusUninstall checks the status shown, the release removed with or without its
// namespace, and each failure.
func TestStatusUninstall(t *testing.T) {
	b := cluster(t)
	ctx := context.Background()
	st := &state.State{Release: "af", Namespace: "forms"}
	if err := Status(ctx, st); err != nil {
		t.Error(err)
	}
	if err := Uninstall(ctx, st, true); err != nil || !b.Called("kubectl delete namespace forms --wait") {
		t.Errorf("purge %v", err)
	}
	b.Add(t, "kubectl", "exit 1")
	if err := Uninstall(ctx, st, true); err == nil {
		t.Error("the namespace stayed")
	}
	if err := Uninstall(ctx, st, false); err != nil {
		t.Errorf("keep %v", err)
	}
	b.Add(t, "helm", "exit 1")
	if Status(ctx, st) == nil || Uninstall(ctx, st, false) == nil {
		t.Error("helm failed")
	}
}

// TestValuesBuilder checks a builder's values : the chart's builder mode with the app it
// dials, its name and its certificate checked, no join token when none was given, its token
// and its volume, and nothing of the app nor of a Runner.
func TestValuesBuilder(t *testing.T) {
	data := values(Options{StorageClass: "fast", Builder: &RunnerOptions{AppURL: "https://forms.example.com", Name: "ansibleforms-builder", Token: "t0123456789abcdef"}})
	var v map[string]any
	if err := yaml.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	b := v["builder"].(map[string]any)
	if b["enabled"] != true || b["appUrl"] != "https://forms.example.com" || b["name"] != "ansibleforms-builder" || b["appTlsVerify"] != true || b["joinToken"] != nil || b["token"] != "t0123456789abcdef" {
		t.Fatalf("builder values = %v", b)
	}
	if st := b["storage"].(map[string]any); st["className"] != "fast" || st["accessMode"] != "ReadWriteOnce" {
		t.Fatalf("builder storage = %v", st)
	}
	if len(v) != 1 || !strings.Contains(string(data), "for an RTE builder") {
		t.Fatalf("a builder only: %s", data)
	}
}

// TestInstallUpgradeAgents checks a builder installed (its role and the app it dials), and
// a Runner's and a builder's upgrade, which back up no database.
func TestInstallUpgradeAgents(t *testing.T) {
	b := cluster(t)
	ctx := context.Background()
	st, err := Install(ctx, Options{Version: "7.8.0", Namespace: "b", Release: "bld", Builder: &RunnerOptions{AppURL: "https://app"}})
	if err != nil || st.Role != "builder" || st.URL != "https://app" {
		t.Fatalf("builder %+v, %v", st, err)
	}
	b.Add(t, "kubectl", "exit 1")
	for _, role := range []string{"runner", "builder"} {
		st.Role, st.Version = role, "7.8.0"
		if undo, err := Upgrade(ctx, st, "7.9.0", false); err != nil || undo.Dump != "" || st.Version != "7.9.0" {
			t.Errorf("%s: %+v, %v", role, undo, err)
		}
	}
}

// TestUninstallKept checks an uninstall that keeps the data : the volumes and Secrets the
// chart kept are listed, by the release's label, no namespace deleted.
func TestUninstallKept(t *testing.T) {
	b := cluster(t)
	b.Add(t, "kubectl", `case "$*" in *"get pvc,secret"*) echo "persistentvolumeclaim/af-mysql-pvc secret/af-keys" ;; esac`)
	st := &state.State{Release: "af", Namespace: "forms"}
	if err := Uninstall(context.Background(), st, false); err != nil {
		t.Fatal(err)
	}
	if !b.Called("kubectl -n forms get pvc,secret -l app.kubernetes.io/instance=af -o name") || b.Called("kubectl delete") {
		t.Errorf("calls %q", b.Calls())
	}
}

// TestKept checks the kept volumes and Secrets listed, and none when kubectl fails.
func TestKept(t *testing.T) {
	b := cluster(t)
	ctx := context.Background()
	b.Add(t, "kubectl", `echo "persistentvolumeclaim/r-rte-pvc secret/r-keys"`)
	if got := Kept(ctx, "ns", "r"); strings.Join(got, ",") != "persistentvolumeclaim/r-rte-pvc,secret/r-keys" {
		t.Errorf("kept %v", got)
	}
	b.Add(t, "kubectl", "exit 1")
	if Kept(ctx, "ns", "r") != nil {
		t.Error("kubectl failed")
	}
}

// TestKeptToken checks the token read back from <release>-keys, and none when it is missing,
// too short, not base64 or kubectl fails.
func TestKeptToken(t *testing.T) {
	b := cluster(t)
	ctx := context.Background()
	for out, want := range map[string]string{"''": "", "c2hvcnQ=": "", "'!!'": "", "a2VwdDAxMjM0NTY3ODlhYmNkZWY=": "kept0123456789abcdef"} {
		b.Add(t, "kubectl", "echo "+out)
		if got := keptToken(ctx, "ns", "r"); got != want {
			t.Errorf("%s: %q, want %q", out, got, want)
		}
	}
	if !b.Called("kubectl -n ns get secret r-keys --ignore-not-found -o jsonpath={.data.RTE_TOKEN}") {
		t.Errorf("calls %q", b.Calls())
	}
	b.Add(t, "kubectl", "exit 1")
	if keptToken(ctx, "ns", "r") != "" {
		t.Error("kubectl failed")
	}
}

// TestInstallOverKept checks an installation over what an uninstall kept : said, and a
// Runner's and a builder's token taken from the kept <release>-keys, which the app knows.
func TestInstallOverKept(t *testing.T) {
	b := cluster(t)
	b.Add(t, "kubectl", `case "$*" in
*"get pvc,secret"*) echo "persistentvolumeclaim/r-rte-pvc secret/r-keys" ;;
*"get secret r-keys"*) echo a2VwdDAxMjM0NTY3ODlhYmNkZWY= ;;
*"get namespace"*) echo '{"metadata":{"labels":{"pod-security.kubernetes.io/enforce":"privileged"}}}' ;;
esac`)
	ctx := context.Background()
	for _, builder := range []bool{false, true} {
		r := &RunnerOptions{AppURL: "https://app", Token: "new0123456789abcdef"}
		o := Options{Version: "7.9.0", Namespace: "ns", Release: "r", Runner: r}
		if builder {
			o.Runner, o.Builder = nil, r
		}
		st, err := Install(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(st.ValuesFile)
		if r.Token != "kept0123456789abcdef" || !strings.Contains(string(data), "kept0123456789abcdef") {
			t.Errorf("builder %v: token %q, values %s", builder, r.Token, data)
		}
	}
	// a controller over its kept data : nothing to take, the chart reads its Secrets back
	if _, err := Install(ctx, Options{Version: "7.9.0", Namespace: "ns", Release: "r", Hostname: "h"}); err != nil {
		t.Fatal(err)
	}
	if b.Called("kubectl label") {
		t.Errorf("a namespace already privileged labelled again: %q", b.Calls())
	}
}

// TestBuildkitElsewhere checks builder.buildkitHost read from the person's values file, and
// none without a file, with one that is missing, not YAML or without it.
func TestBuildkitElsewhere(t *testing.T) {
	dir := t.TempDir()
	file := func(name, body string) string {
		p := filepath.Join(dir, name)
		_ = os.WriteFile(p, []byte(body), 0o600)
		return p
	}
	for path, want := range map[string]bool{
		"":                                 false,
		filepath.Join(dir, "missing.yaml"): false,
		file("bad.yaml", "builder: [x"):    false,
		file("none.yaml", "builder:\n  env: {}\n"):                           false,
		file("empty.yaml", "builder:\n  buildkitHost: '  '\n"):               false,
		file("set.yaml", "builder:\n  buildkitHost: tcp://buildkitd:1234\n"): true,
	} {
		if got := buildkitElsewhere(path); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
}

// TestAllowPrivileged checks a builder's namespace : created when missing then labelled, an
// existing one labelled unless it enforces privileged already, one kubectl cannot read
// labelled anyway, and the commands an admin runs said when it cannot create or label.
func TestAllowPrivileged(t *testing.T) {
	b := cluster(t)
	ctx := context.Background()
	label := "kubectl label namespace bld --overwrite pod-security.kubernetes.io/enforce=privileged pod-security.kubernetes.io/audit=privileged pod-security.kubernetes.io/warn=privileged"
	// missing : created, then labelled
	if err := allowPrivileged(ctx, "bld"); err != nil || !b.Called("kubectl create namespace bld") || !b.Called(label) {
		t.Errorf("missing: %v, %q", err, b.Calls())
	}
	b.Add(t, "kubectl", `case "$*" in *create*) echo forbidden >&2; exit 1 ;; esac`)
	if err := allowPrivileged(ctx, "bld"); err == nil || !strings.Contains(err.Error(), "kubectl create namespace bld && kubectl label namespace bld --overwrite") {
		t.Errorf("not created: %v", err)
	}
	// baseline : labelled ; privileged already : left as it is
	b.Add(t, "kubectl", `case "$*" in *"get namespace"*) echo '{"metadata":{"labels":{"pod-security.kubernetes.io/enforce":"baseline"}}}' ;; esac`)
	if err := allowPrivileged(ctx, "bld"); err != nil {
		t.Error(err)
	}
	b.Add(t, "kubectl", `case "$*" in *"get namespace"*) echo '{"metadata":{"labels":{"pod-security.kubernetes.io/enforce":"privileged"}}}' ;; *label*) exit 1 ;; esac`)
	if err := allowPrivileged(ctx, "bld"); err != nil {
		t.Errorf("privileged already: %v", err)
	}
	// cannot read it nor label it
	b.Add(t, "kubectl", `case "$*" in *"get namespace"*) exit 1 ;; *label*) echo forbidden >&2; exit 1 ;; esac`)
	if err := allowPrivileged(ctx, "bld"); err == nil || !strings.Contains(err.Error(), label[len("kubectl "):]) || strings.Contains(err.Error(), "create namespace") {
		t.Errorf("not labelled: %v", err)
	}
}

// TestInstallBuilderNamespace checks a builder's namespace labelled before helm installs it,
// a failed labelling stopping the installation, and none labelled for a builder with a
// BuildKit elsewhere (builder.buildkitHost in the person's values) nor for a Runner.
func TestInstallBuilderNamespace(t *testing.T) {
	b := cluster(t)
	ctx := context.Background()
	o := Options{Version: "7.9.0", Namespace: "bld", Release: "b", Builder: &RunnerOptions{AppURL: "https://app"}}
	if _, err := Install(ctx, o); err != nil || !b.Called("kubectl label namespace bld") {
		t.Fatalf("%v, %q", err, b.Calls())
	}
	calls := b.Calls()
	if !strings.HasPrefix(calls[len(calls)-1], "helm upgrade --install") {
		t.Errorf("helm not last: %q", calls)
	}
	b.Add(t, "kubectl", `case "$*" in *label*) exit 1 ;; esac`)
	if _, err := Install(ctx, o); err == nil || !strings.Contains(err.Error(), "pod-security.kubernetes.io/enforce=privileged") {
		t.Errorf("labelling failed: %v", err)
	}
	if calls := b.Calls(); strings.HasPrefix(calls[len(calls)-1], "helm") {
		t.Errorf("helm ran after a failed labelling: %q", calls)
	}
	extra := filepath.Join(t.TempDir(), "mine.yaml")
	_ = os.WriteFile(extra, []byte("builder:\n  buildkitHost: tcp://buildkitd:1234\n"), 0o600)
	o.ExtraValues = extra
	if _, err := Install(ctx, o); err != nil {
		t.Errorf("a BuildKit elsewhere: %v", err)
	}
	if _, err := Install(ctx, Options{Version: "7.9.0", Namespace: "rn", Release: "r", Runner: &RunnerOptions{AppURL: "https://app"}}); err != nil || b.Called("kubectl get namespace rn") {
		t.Errorf("a Runner: %v, %q", err, b.Calls())
	}
}
