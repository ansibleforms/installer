package compose

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ansibleforms/installer/internal/fakebin"
	"github.com/ansibleforms/installer/internal/system"
)

// realShell makes the fake sh run its script for real, with the system's cat and mv.
func realShell(t *testing.T, b *fakebin.Bin) {
	b.Add(t, "sh", `PATH=/bin:/usr/bin exec /bin/sh "$@"`)
}

const configBefore = "roles:\n  - name: admin\ncategories: []\n"

// moveConfig does to a data folder what AnsibleForms 7.11.0 does on its first start.
func moveConfig(t *testing.T, data string) {
	t.Helper()
	put(t, data, map[string]string{"config.yaml": "{}\n", "roles/roles.yaml": "controller_roles: []\n", "categories/categories.yaml": "x"})
}

// TestUpgradeRollbackConfig checks an upgrade that crosses 7.11.0 on Compose: config.yaml saved
// with the backup and put back by the rollback, the folders made since moved aside, the demo
// roles of the new version's files not added ; and a file that cannot be saved stopping the upgrade.
func TestUpgradeRollbackConfig(t *testing.T) {
	h := newHost(t)
	st := installedOn(t, h, RoleController)
	geteuid = func() int { return 1000 }
	realShell(t, h.bin)
	data := filepath.Join(h.dir, "data")
	put(t, data, map[string]string{"config.yaml": configBefore})
	put(t, h.repo, map[string]string{"data/roles/roles.yaml": "controller_roles: []\n"})
	st.Version = "7.10.0"
	t.Setenv("ANSWERS", "")
	undo, err := Upgrade(context.Background(), st, "7.13.0", nil)
	if err == nil || undo == nil || undo.Config == nil || undo.Config.File != strings.TrimSuffix(undo.Dump, ".sql")+".config.yaml" {
		t.Fatalf("undo %+v, %v", undo, err)
	}
	if _, err := os.Stat(filepath.Join(data, "roles")); err == nil {
		t.Error("the demo roles added")
	}
	moveConfig(t, data)
	if err := Rollback(context.Background(), st, undo); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(data, "config.yaml")); string(got) != configBefore {
		t.Errorf("config.yaml %q", got)
	}
	for _, d := range []string{"roles", "categories"} {
		if _, err := os.Stat(filepath.Join(data, d)); err == nil {
			t.Errorf("%s left in place", d)
		}
		if aside, _ := filepath.Glob(filepath.Join(data, d+".7.13.0.*")); len(aside) != 1 {
			t.Errorf("%s aside: %v", d, aside)
		}
	}
	h.bin.Add(t, "sh", "exit 1")
	if undo, err := Upgrade(context.Background(), st, "7.13.0", nil); err == nil || undo != nil || !strings.Contains(err.Error(), "config.yaml") {
		t.Errorf("not saved: %+v, %v", undo, err)
	}
}

// TestSaveConfig checks what is saved: nothing unless the upgrade crosses 7.11.0, no copy
// without a config file (the database holds the config), a folder there before the upgrade left
// in place, and a copy that cannot be written.
func TestSaveConfig(t *testing.T) {
	b := fakebin.New(t)
	realShell(t, b)
	ctx := context.Background()
	was := geteuid
	geteuid = func() int { return 0 }
	defer func() { geteuid = was }()
	data := t.TempDir()
	sh, dest := dataShell(system.Docker, data), filepath.Join(t.TempDir(), "c.yaml")
	for _, v := range [][2]string{{"7.11.0", "7.13.0"}, {"7.9.0", "7.10.0"}, {"x", "7.13.0"}, {"7.9.0", "x"}} {
		if c, err := SaveConfig(ctx, sh, v[0], v[1], "config.yaml", dest); c != nil || err != nil {
			t.Errorf("%v: %+v, %v", v, c, err)
		}
	}
	if b.Calls() != nil {
		t.Errorf("calls %q", b.Calls())
	}
	put(t, data, map[string]string{"constants/mine.yaml": "x"})
	c, err := SaveConfig(ctx, sh, "7.6.0", "7.11.0", "config.yaml", dest)
	if err != nil || c.File != "" || strings.Join(c.Made, ",") != "roles,categories" {
		t.Fatalf("no config file: %+v, %v", c, err)
	}
	if _, err := os.Stat(dest); err == nil {
		t.Error("an empty copy left")
	}
	put(t, data, map[string]string{"roles/roles.yaml": "x"})
	c.Restore(ctx, sh)
	if _, err := os.Stat(filepath.Join(data, "config.yaml")); err == nil {
		t.Error("a config file made where there was none")
	}
	if _, err := os.Stat(filepath.Join(data, "roles")); err == nil {
		t.Error("roles left in place")
	}
	if _, err := os.Stat(filepath.Join(data, "constants", "mine.yaml")); err != nil {
		t.Error("constants of before moved")
	}
	if _, err := SaveConfig(ctx, sh, "7.6.0", "7.11.0", "config.yaml", filepath.Join(dest, "none", "c")); err == nil {
		t.Error("a copy that cannot be written")
	}
}

// TestRestoreConfig checks the config file named by CONFIG_PATH of the container, a read-only
// one left as it is, and a restore that fails: only said, the rollback goes on.
func TestRestoreConfig(t *testing.T) {
	b := fakebin.New(t)
	realShell(t, b)
	ctx := context.Background()
	was := geteuid
	geteuid = func() int { return 0 }
	defer func() { geteuid = was }()
	data := t.TempDir()
	put(t, data, map[string]string{"mine.yaml": configBefore})
	t.Setenv("CONFIG_PATH", filepath.Join(data, "mine.yaml"))
	sh := dataShell(system.Docker, data)
	c, err := SaveConfig(ctx, sh, "7.6.0", "7.13.0", "", filepath.Join(t.TempDir(), "c.yaml"))
	if err != nil || c.File == "" {
		t.Fatalf("%+v, %v", c, err)
	}
	put(t, data, map[string]string{"mine.yaml": "{}\n"})
	if os.Geteuid() != 0 {
		_ = os.Chmod(filepath.Join(data, "mine.yaml"), 0o444)
		c.Restore(ctx, sh)
		if got, _ := os.ReadFile(filepath.Join(data, "mine.yaml")); string(got) != "{}\n" {
			t.Errorf("a read-only file written: %q", got)
		}
		_ = os.Chmod(filepath.Join(data, "mine.yaml"), 0o644)
	}
	c.Restore(ctx, sh)
	if got, _ := os.ReadFile(filepath.Join(data, "mine.yaml")); string(got) != configBefore {
		t.Errorf("mine.yaml %q", got)
	}
	b.Add(t, "sh", "exit 1")
	c.Restore(ctx, sh)
	(&SavedConfig{Version: "7.13.0"}).Restore(ctx, sh)
	(&SavedConfig{File: "/none"}).Restore(ctx, sh)
	var none *SavedConfig
	none.Restore(ctx, sh)
}

// TestRestoreConfigNeverEmpty checks the config file kept as it is, and the folders in place, when
// the saved copy cannot be read, is empty, or arrives cut short.
func TestRestoreConfigNeverEmpty(t *testing.T) {
	b := fakebin.New(t)
	realShell(t, b)
	was := geteuid
	geteuid = func() int { return 0 }
	defer func() { geteuid = was }()
	data := t.TempDir()
	moveConfig(t, data)
	empty := filepath.Join(t.TempDir(), "empty.yaml")
	whole := filepath.Join(t.TempDir(), "whole.yaml")
	_ = os.WriteFile(empty, nil, 0o600)
	_ = os.WriteFile(whole, []byte(configBefore), 0o600)
	sh := dataShell(system.Docker, data)
	cut := func(script string, args ...string) (string, string, []string) {
		dir, name, argv := sh(script, args...)
		return dir, name, append([]string{"-c", "head -c 5 | sh -c \"$@\"", "sh"}, argv[1:]...)
	}
	for name, c := range map[string]struct {
		file string
		sh   DataShell
	}{"missing": {"/none.yaml", sh}, "empty": {empty, sh}, "cut short": {whole, cut}} {
		(&SavedConfig{File: c.file, Path: "config.yaml", Version: "7.13.0", Made: []string{"roles"}}).Restore(context.Background(), c.sh)
		if got, _ := os.ReadFile(filepath.Join(data, "config.yaml")); string(got) != "{}\n" {
			t.Errorf("%s: config.yaml %q", name, got)
		}
		if _, err := os.Stat(filepath.Join(data, "roles", "roles.yaml")); err != nil {
			t.Errorf("%s: roles moved without config.yaml back", name)
		}
		if _, err := os.Stat(filepath.Join(data, "config.yaml.restore")); err == nil {
			t.Errorf("%s: a partial copy left", name)
		}
	}
}

// TestDataShell checks how a script reaches the data folder: directly as root or as its owner,
// through podman unshare, through a container for another user of Docker.
func TestDataShell(t *testing.T) {
	was := geteuid
	defer func() { geteuid = was }()
	for _, c := range []struct {
		uid  int
		r    system.Runtime
		want string
	}{
		{0, system.Podman, "/data: sh -c x sh a"},
		{1000, system.Docker, "/data: sh -c x sh a"},
		{1000, system.Podman, "/data: podman unshare sh -c x sh a"},
		{1001, system.Docker, ": docker run --rm -i -v /data:/d -w /d busybox sh -c x sh a"},
	} {
		geteuid = func() int { return c.uid }
		dir, name, args := dataShell(c.r, "/data")("x", "a")
		if got := dir + ": " + name + " " + strings.Join(args, " "); got != c.want {
			t.Errorf("uid %d on %s: %s", c.uid, c.r, got)
		}
	}
}

// TestConfigPath checks CONFIG_PATH of the .env read as a path of the data folder.
func TestConfigPath(t *testing.T) {
	for env, want := range map[string]string{
		"": "config.yaml",
		"CONFIG_PATH=/app/dist/persistent/conf/base.yaml\n": "conf/base.yaml",
		"CONFIG_PATH=/etc/elsewhere.yaml\n":                 "config.yaml",
	} {
		if got := configPath(env); got != want {
			t.Errorf("%q: %s", env, got)
		}
	}
}
