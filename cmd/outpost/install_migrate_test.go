package main

import (
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const oldUnit = `[Unit]
Description=Outpost controller
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/bin/outpost controller --data "/var/lib/out post" --listen :8443 --advertise https://192.0.2.10:8443
Restart=always
RestartSec=3
RestartPreventExitStatus=75

[Install]
WantedBy=multi-user.target
`

func TestOldControllerUnitIsRecognised(t *testing.T) {
	args, ok := oldControllerUnitArgs(oldUnit)
	want := []string{"controller", "--data", "/var/lib/out post", "--listen", ":8443", "--advertise", "https://192.0.2.10:8443"}
	if !ok || !reflect.DeepEqual(args, want) {
		t.Fatalf("got %q ok=%v", args, ok)
	}
	// Older installers wrote no RestartPreventExitStatus line.
	if _, ok := oldControllerUnitArgs(strings.Replace(oldUnit, "RestartPreventExitStatus=75\n", "", 1)); !ok {
		t.Error("a unit without RestartPreventExitStatus is still an installer's unit")
	}
	// What this version writes for the same arguments starts the same program the same way.
	nu := unitTextWith("controller", "Outpost controller", "root", "", args, unitOpts{})
	got, ok := execStartArgs(nu)
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("the new unit starts %q, want %q", got, want)
	}
}

// Anything a person added or changed means "not ours": the migration must leave the unit alone.
func TestHandEditedUnitIsLeftAlone(t *testing.T) {
	for name, edit := range map[string]func(string) string{
		"comment": func(u string) string { return "# mine\n" + u },
		"extra setting": func(u string) string {
			return strings.Replace(u, "Type=simple\n", "Type=simple\nEnvironment=HTTPS_PROXY=http://192.0.2.1:3128\n", 1)
		},
		"other user": func(u string) string { return strings.Replace(u, "Type=simple\n", "Type=simple\nUser=outpost\n", 1) },
		"after a mount": func(u string) string {
			return strings.Replace(u, "After=network-online.target", "After=network-online.target mnt-nas.mount", 1)
		},
		"other program": func(u string) string { return strings.Replace(u, "/usr/local/bin/outpost", "/opt/outpost", 1) },
		"node":          func(u string) string { return strings.Replace(u, "outpost controller", "outpost node", 1) },
		"wrapper":       func(u string) string { return strings.Replace(u, "ExecStart=", "ExecStart=/usr/bin/nice ", 1) },
		"percent":       func(u string) string { return strings.Replace(u, ":8443 ", ":8443 --data /d/%h ", 1) },
		"two starts": func(u string) string {
			return strings.Replace(u, "Restart=always", "ExecStart=/bin/true\nRestart=always", 1)
		},
		"no data": func(u string) string { return strings.Replace(u, `--data "/var/lib/out post" `, "", 1) },
		"confined": func(u string) string {
			return strings.Replace(u, "Type=simple\n", "Type=simple\nProtectSystem=full\n", 1)
		},
	} {
		if _, ok := oldControllerUnitArgs(edit(oldUnit)); ok {
			t.Errorf("%s: a changed unit was taken for an installer's unit", name)
		}
	}
}

func TestUnitWritableSurvivesReinstall(t *testing.T) {
	unixOnly(t)
	args := []string{"controller", "--data", "/var/lib/outpost/controller", "--listen", ":8443"}
	u := unitTextWith("controller", "Outpost controller", "root", "", args, unitOpts{Writable: []string{"/backups/my nas", "/srv/50% b"}})
	got := unitWritable(u)
	if want := []string{"/backups/my nas", "/srv/50% b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if unitWritable(oldUnit) != nil {
		t.Error("an old unit names no writable folders")
	}
}

func TestConfinementPropsCoverEveryRule(t *testing.T) {
	unixOnly(t)
	u := unitTextWith("controller", "Outpost controller", "root", "", []string{"controller", "--data", "/d"}, unitOpts{Writable: []string{"/b"}})
	props := strings.Join(confinementProps(u), "\n")
	for _, l := range strings.Split(strings.TrimSpace(controllerHardening), "\n") {
		if !strings.Contains(props, "--property="+l) {
			t.Errorf("the check unit lacks %s", l)
		}
	}
	for _, want := range []string{"--property=ReadWritePaths=/d", "--property=ReadWritePaths=-/b"} {
		if !strings.Contains(props, want) {
			t.Errorf("the check unit lacks %s", want)
		}
	}
	if strings.Contains(props, "Exec") || strings.Contains(props, "Restart") || strings.Contains(props, "#") {
		t.Errorf("the check unit must carry only the rules:\n%s", props)
	}
}

func TestSavedBackupDir(t *testing.T) {
	unixOnly(t)
	d := t.TempDir()
	if savedBackupDir(d) != "" {
		t.Error("no settings: no folder")
	}
	write := func(s string) { _ = os.WriteFile(filepath.Join(d, "settings.json"), []byte(s), 0o600) }
	write(`{"backup_enabled":true,"backup_dir":"/srv/backups/"}`)
	if got := savedBackupDir(d); got != "/srv/backups" {
		t.Errorf("got %q", got)
	}
	write(`{"backup_enabled":false,"backup_dir":"/srv/backups"}`)
	if savedBackupDir(d) != "" {
		t.Error("backups off: no folder")
	}
	write(`{"backup_enabled":true,"backup_dir":"relative"}`)
	if savedBackupDir(d) != "" {
		t.Error("a relative folder must be ignored")
	}
}

func TestKeepInstalledFlags(t *testing.T) {
	unixOnly(t) // reads a systemd unit
	fsf := flag.NewFlagSet("t", flag.ContinueOnError)
	listen := fsf.String("listen", ":8443", "")
	data := fsf.String("data", "/var/lib/outpost/controller", "")
	adv := fsf.String("advertise", "", "")
	_ = fsf.Parse([]string{"--listen", ":9000"})
	keepInstalledFlags(fsf, oldUnit)
	if *listen != ":9000" || *data != "/var/lib/out post" || *adv != "https://192.0.2.10:8443" {
		t.Errorf("listen=%q data=%q advertise=%q", *listen, *data, *adv)
	}
}

// Outside systemd (no INVOCATION_ID) the migration returns before it looks at anything. This is the only
// part of migrateControllerUnit a Go test can reach; the rest needs a real systemd (testing/README.md).
func TestMigrateControllerUnitNeedsSystemd(t *testing.T) {
	old := confinementWorks
	defer func() { confinementWorks = old }()
	confinementWorks = func(string, string) error { t.Error("the migration ran outside the service"); return nil }
	t.Setenv("INVOCATION_ID", "")
	migrateControllerUnit(t.TempDir())
}

// A folder that would hand back what the confinement takes away is refused wherever it came from; the
// installer never takes one from settings.json, which the confined service can write.
func TestWritableAllowed(t *testing.T) {
	unixOnly(t)
	for _, bad := range []string{"/", "/etc", "/etc/cron.d", "/usr/local/bin", "/var", "/var/spool/cron", "/root", "/root/.ssh", "/home", "/boot", "/run/x", "/srv", "/mnt", "relative", "/var/lib", "/etc/../etc/x", "/srv/../etc"} {
		if writableAllowed(bad) {
			t.Errorf("%s must not be allowed", bad)
		}
	}
	for _, ok := range []string{"/srv/backups", "/home/me/backups", "/var/backups/outpost", "/backup", "/data/outpost backups", "/opt/outpost-backups"} {
		if !writableAllowed(ok) {
			t.Errorf("%s should be allowed", ok)
		}
	}
	u := unitTextWith("controller", "Outpost controller", "root", "", []string{"controller", "--data", "/d"}, unitOpts{Writable: []string{"/", "/etc", "/srv/b"}})
	if strings.Contains(u, "ReadWritePaths=-/\n") || strings.Contains(u, "/etc\n") || !strings.Contains(u, "ReadWritePaths=-/srv/b\n") {
		t.Errorf("system folders reached the unit:\n%s", u)
	}
}

func TestPathAllowedBy(t *testing.T) {
	unixOnly(t)
	if !pathAllowedBy("/mnt/nas/b", "/d", nil) || !pathAllowedBy("/d/backups", "/d", nil) || !pathAllowedBy("/srv/b/x", "/d", []string{"/srv/b"}) {
		t.Error("a folder inside an allowed one is allowed")
	}
	if pathAllowedBy("/srv/backups", "/d", []string{"/srv/b"}) || pathAllowedBy("/mntx", "/d", nil) {
		t.Error("a name that only starts the same is not inside")
	}
}
