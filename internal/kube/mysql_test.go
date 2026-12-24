package kube

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ansibleforms/installer/internal/fakebin"
	"github.com/ansibleforms/installer/internal/state"
)

// release76 is a release of 7.6 with the chart's MySQL 8.4, whose upgrade brings MySQL 9.7, on a
// fake cluster. FAIL names a part of the kubectl or helm call that fails ; RUNNING is the image of
// its MySQL, USERS its users on mysql_native_password, PODS its MySQL pods, SHOWN the chart's
// values and VALUES the release's.
//
// Args:
//
//	t: the test.
//	values: the installer's values file.
//
// Returns:
//
//	The fake programs and the installation.
func release76(t *testing.T, values string) (*fakebin.Bin, *state.State) {
	t.Helper()
	b := cluster(t)
	for k, v := range map[string]string{"FAIL": "", "RUNNING": "mysql:8.4", "USERS": "", "PODS": "mysql:9.7 containerd://1",
		"SHOWN": "containers: {mysql: {image: 'mysql:9.7'}}", "VALUES": "null", "AF_CHART": ""} {
		t.Setenv(k, v)
	}
	b.Add(t, "kubectl", `case "kubectl $*" in *"${FAIL:-//none//}"*) echo "kubectl failed" >&2; exit 1 ;; esac
case "$*" in
*"get deploy/af-mysql"*) echo "$RUNNING" ;;
*"get pods"*) printf '%b\n' "$PODS" ;;
*mysqldump*) echo "-- dump" ;;
*--skip-column-names*) printf '%b' "$USERS" ;;
esac`)
	b.Add(t, "helm", `case "helm $*" in *"${FAIL:-//none//}"*) echo "Error: helm failed" >&2; exit 1 ;; esac
case "$*" in
"show values"*) echo "$SHOWN" ;;
"get values"*) echo "$VALUES" ;;
esac`)
	file := filepath.Join(t.TempDir(), "af-values.yaml")
	_ = os.WriteFile(file, []byte(values), 0o600)
	return b, &state.State{Mode: state.Kubernetes, Role: "controller", Release: "af", Namespace: "forms", Version: "7.6.0", ValuesFile: file}
}

// changed tells whether the release was backed up, upgraded or rolled back.
func changed(b *fakebin.Bin) bool {
	return b.Called("helm upgrade") || b.Called("helm rollback") || strings.Contains(strings.Join(b.Calls(), "\n"), "mysqldump")
}

// TestPrepareMySQL checks an upgrade to MySQL 9.7 that nothing stops, and what does: a user on
// mysql_native_password, the line of my.cnf in the values, both ; and nothing changed then.
func TestPrepareMySQL(t *testing.T) {
	ctx := context.Background()
	b, st := release76(t, "ingress: {}\n")
	p, err := Prepare(ctx, st, "7.13.0")
	if err != nil || p.MySQLFrom != "mysql:8.4" || p.MySQLTo != "mysql:9.7" || p.Check() != nil {
		t.Fatalf("%+v, %v", p, err)
	}
	if d := p.Describe(); len(d) != 1 || !strings.Contains(d[0], "8.4") || !strings.Contains(d[0], "9.7") {
		t.Errorf("described %q", d)
	}
	if !b.Called("helm show values " + Chart + " --version 7.13.0") {
		t.Errorf("calls %q", b.Calls())
	}
	b, st = release76(t, "mysql:\n  config: |\n    [mysqld]\n    mysql_native_password=ON\n")
	t.Setenv("USERS", `report\t%\nroot\tlocalhost\n`)
	p, err = Prepare(ctx, st, "7.13.0")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"'report'@'%', 'root'@'localhost'", "ALTER USER 'report'@'%'", "kubectl -n forms exec -it deploy/af-mysql -- mysql -uroot -p", "mysql.config in " + st.ValuesFile} {
		if !strings.Contains(p.Blocked, want) {
			t.Errorf("%q is not said: %s", want, p.Blocked)
		}
	}
	if undo, err := Upgrade(ctx, st, "7.13.0", false); err == nil || undo != nil || changed(b) || st.Version != "7.6.0" {
		t.Errorf("blocked: %+v, %v, %q", undo, err, b.Calls())
	}
}

// TestPrepareMySQLNone checks the upgrades that move no MySQL: a Runner, an external database now
// or in the new values, a MySQL of 9.7 already, one the person's own values keep, a MySQL a
// rollback kept.
func TestPrepareMySQLNone(t *testing.T) {
	ctx := context.Background()
	for name, setup := range map[string]func(t *testing.T, st *state.State) string{
		"runner":   func(t *testing.T, st *state.State) string { st.Role = "runner"; return "7.13.0" },
		"external": func(t *testing.T, st *state.State) string { t.Setenv("RUNNING", ""); return "7.13.0" },
		"turned off": func(t *testing.T, st *state.State) string {
			_ = os.WriteFile(st.ValuesFile, []byte("mysql: {enabled: false}"), 0o600)
			return "7.13.0"
		},
		"9.7 already": func(t *testing.T, st *state.State) string { t.Setenv("RUNNING", "mysql:9.7"); return "7.13.0" },
		"own image": func(t *testing.T, st *state.State) string {
			st.ExtraValues = filepath.Join(t.TempDir(), "mine.yaml")
			_ = os.WriteFile(st.ExtraValues, []byte("containers: {mysql: {image: 'mysql:8.4.11'}}"), 0o600)
			return "7.13.0"
		},
		"kept": func(t *testing.T, st *state.State) string { st.MySQLImage = "mysql:9.7"; return "7.6.1" },
	} {
		t.Run(name, func(t *testing.T) {
			_, st := release76(t, "{}")
			t.Setenv("USERS", `report\t%\n`)
			p, err := Prepare(ctx, st, setup(t, st))
			if err != nil || p.MySQLTo != "" || p.Check() != nil || p.Describe() != nil {
				t.Errorf("%+v, %v", p, err)
			}
		})
	}
}

// TestPrepareMySQLFails checks what cannot be read or asked, which stops the upgrade before
// anything changes.
func TestPrepareMySQLFails(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, st *state.State){
		"cluster":     func(t *testing.T, st *state.State) { t.Setenv("FAIL", "get deploy/af-mysql") },
		"chart":       func(t *testing.T, st *state.State) { t.Setenv("FAIL", "helm show") },
		"chart yaml":  func(t *testing.T, st *state.State) { t.Setenv("SHOWN", "containers: [") },
		"values":      func(t *testing.T, st *state.State) { st.ExtraValues = "/none.yaml" },
		"values yaml": func(t *testing.T, st *state.State) { _ = os.WriteFile(st.ValuesFile, []byte("mysql: ["), 0o600) },
		"database":    func(t *testing.T, st *state.State) { t.Setenv("FAIL", "--skip-column-names") },
		"users":       func(t *testing.T, st *state.State) { t.Setenv("USERS", "what is this") },
	} {
		t.Run(name, func(t *testing.T) {
			b, st := release76(t, "{}")
			setup(t, st)
			if undo, err := Upgrade(context.Background(), st, "7.13.0", false); err == nil || undo != nil || changed(b) {
				t.Errorf("%+v, %v, %q", undo, err, b.Calls())
			}
		})
	}
}

// TestRollbackMySQL checks the rollback of an upgrade whose MySQL 9.7 started: the app stopped,
// the backup loaded, then the previous chart with the values of before and MySQL 9.7, kept for
// the next upgrade below 7.7.0 and not for one above.
func TestRollbackMySQL(t *testing.T) {
	ctx := context.Background()
	b, st := release76(t, "{}")
	t.Setenv("VALUES", "ingress: {hostname: forms.example.com}")
	t.Setenv("FAIL", "helm upgrade")
	undo, err := Upgrade(ctx, st, "7.13.0", false)
	if err == nil || undo == nil || undo.MySQLTo != "mysql:9.7" {
		t.Fatalf("%+v, %v", undo, err)
	}
	if v, _ := os.ReadFile(undo.Values); string(v) != "ingress: {hostname: forms.example.com}\n" {
		t.Errorf("values %q", v)
	}
	t.Setenv("FAIL", "wait --for=delete") // no pod left to wait for
	if err := Rollback(ctx, st, undo); err != nil {
		t.Fatal(err)
	}
	next := 0
	calls := b.Calls()
	for _, want := range []string{"kubectl -n forms scale deploy/af-server --replicas=0", "kubectl -n forms rollout status deploy/af-mysql", "kubectl -n forms exec -i deploy/af-mysql",
		"helm upgrade af " + Chart + " --version 7.6.0 --namespace forms --values " + undo.Values + " --set containers.mysql.image=mysql:9.7 --wait"} {
		i := next
		for i < len(calls) && !strings.HasPrefix(calls[i], want) {
			i++
		}
		// the users asked before the upgrade went through the same exec : from the scale on
		if i == len(calls) {
			t.Fatalf("%q missing or out of order: %q", want, calls)
		}
		next = i + 1
	}
	if b.Called("helm rollback") {
		t.Error("helm rollback would bring MySQL 8.4 back")
	}
	if saved, err := state.Load(); err != nil || saved.Version != "7.6.0" || saved.MySQLImage != "mysql:9.7" {
		t.Errorf("state %+v, %v", saved, err)
	}
	if args := strings.Join(helmArgs(st, "7.6.1"), " "); !strings.HasSuffix(args, "--set containers.mysql.image=mysql:9.7") {
		t.Errorf("to 7.6.1: %s", args)
	}
	if args := strings.Join(helmArgs(st, "7.7.0"), " "); strings.Contains(args, "--set") {
		t.Errorf("to 7.7.0: %s", args)
	}
}

// TestRollbackMySQLNotStarted checks a new MySQL that never started (its image cannot be pulled):
// the files are still the old one's, and helm rollback brings it back.
func TestRollbackMySQLNotStarted(t *testing.T) {
	ctx := context.Background()
	b, st := release76(t, "{}")
	for pods, want := range map[string]bool{
		"mysql:9.7 ": false, `mysql:8.4 containerd://1`: false, `mysql:8.4 containerd://1\nmysql:9.7 containerd://2`: true, "": true,
	} {
		t.Setenv("PODS", pods)
		if got := mysqlStarted(ctx, st, "mysql:9.7"); got != want {
			t.Errorf("%q: %v", pods, got)
		}
	}
	t.Setenv("FAIL", "get pods")
	if !mysqlStarted(ctx, st, "mysql:9.7") {
		t.Error("unknown: may have started")
	}
	t.Setenv("FAIL", "")
	t.Setenv("PODS", "mysql:9.7 ")
	dump := filepath.Join(t.TempDir(), "d.sql")
	_ = os.WriteFile(dump, []byte("--"), 0o600)
	if err := Rollback(ctx, st, &Undo{Version: "7.6.0", Dump: dump, MySQLTo: "mysql:9.7"}); err != nil || !b.Called("helm rollback af") || st.MySQLImage != "" {
		t.Errorf("%v, %+v, %q", err, st, b.Calls())
	}
}

// TestRollbackMySQLFails checks each step that fails, and that MySQL 9.7 is kept once the backup
// is loaded in it, also when helm fails then ; and values that cannot be saved before the upgrade.
func TestRollbackMySQLFails(t *testing.T) {
	ctx := context.Background()
	for fail, kept := range map[string]string{"scale deploy": "", "rollout status": "", "exec -i": "", "helm upgrade": "mysql:9.7", "state": "mysql:9.7"} {
		t.Run(fail, func(t *testing.T) {
			_, st := release76(t, "{}")
			dump := filepath.Join(t.TempDir(), "d.sql")
			_ = os.WriteFile(dump, []byte("--"), 0o600)
			t.Setenv("FAIL", fail)
			if fail == "state" {
				t.Setenv("XDG_CONFIG_HOME", dump)
			}
			if err := Rollback(ctx, st, &Undo{Version: "7.6.0", Dump: dump, MySQLTo: "mysql:9.7", Values: "/v.yaml"}); err == nil || st.MySQLImage != kept {
				t.Errorf("%v, %+v", err, st)
			}
		})
	}
	b, st := release76(t, "{}")
	t.Setenv("FAIL", "helm get values")
	if undo, err := Upgrade(ctx, st, "7.13.0", false); err == nil || undo != nil || b.Called("helm upgrade") {
		t.Errorf("values unknown: %+v, %v", undo, err)
	}
	b, st = release76(t, "{}")
	b.Add(t, "helm", `case "$*" in
"show values"*) echo "$SHOWN" ;;
"get values"*) /bin/chmod 0500 "$XDG_CONFIG_HOME/ansibleforms/backups" ;;
esac`)
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(filepath.Dir(state.Path()), "backups"), 0o700) })
	if undo, err := Upgrade(ctx, st, "7.13.0", false); err == nil || undo != nil || b.Called("helm upgrade") {
		t.Errorf("values not saved: %+v, %v", undo, err)
	}
}

// TestPreviousChart checks where the previous chart comes from: AF_CHART only when it is an
// address, which has every version.
func TestPreviousChart(t *testing.T) {
	for c, want := range map[string]string{"": Chart, t.TempDir(): Chart, "/x/ansibleforms-7.13.0.tgz": Chart, "oci://mirror.example.com/ansibleforms": "oci://mirror.example.com/ansibleforms"} {
		t.Setenv("AF_CHART", c)
		if got := previousChart(); got != want {
			t.Errorf("%q: %s", c, got)
		}
	}
}
