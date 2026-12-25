package platform

import (
	"os"
	"path/filepath"
	"testing"
)

// sysTree makes a /sys and /proc with these files.
func sysTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for p, text := range files {
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestLinuxPower(t *testing.T) {
	const ps, chassis, zone = "sys/class/power_supply/", "sys/class/dmi/id/chassis_type", "sys/class/thermal/thermal_zone0/"
	laptop := func(more map[string]string) map[string]string {
		m := map[string]string{chassis: "10\n", ps + "BAT0/type": "Battery\n", ps + "BAT0/status": "Discharging\n", ps + "BAT0/capacity": "63\n",
			ps + "AC/type": "Mains\n", ps + "AC/online": "0\n"}
		for k, v := range more {
			m[k] = v
		}
		return m
	}
	none := Power{Percent: -1}
	for name, c := range map[string]struct {
		files map[string]string
		want  Power
	}{
		"on battery":            {laptop(nil), Power{Laptop: true, OnBattery: true, Percent: 63}},
		"plugged in":            {laptop(map[string]string{ps + "AC/online": "1", ps + "BAT0/status": "Charging"}), Power{Laptop: true, Percent: 63}},
		"a weak charger":        {laptop(map[string]string{ps + "AC/online": "1"}), Power{Laptop: true, Percent: 63}},
		"charged over USB-C":    {laptop(map[string]string{ps + "ucsi/type": "USB", ps + "ucsi/online": "1"}), Power{Laptop: true, Percent: 63}},
		"held at a charge":      {laptop(map[string]string{ps + "BAT0/status": "Not charging"}), Power{Laptop: true, Percent: 63}},
		"second battery drains": {laptop(map[string]string{ps + "BAT0/status": "Unknown", ps + "BAT1/type": "Battery", ps + "BAT1/status": "Discharging"}), Power{Laptop: true, OnBattery: true, Percent: 63}},
		"says nothing now":      {laptop(map[string]string{ps + "BAT0/status": "Unknown"}), Power{Unknown: true, Percent: -1}},
		"desktop with a UPS":    {laptop(map[string]string{chassis: "3"}), none},
		"server with a UPS":     {map[string]string{chassis: "23", ps + "ups/type": "UPS", ps + "ups/status": "Discharging"}, none},
		"board with a battery":  {map[string]string{ps + "hat/type": "Battery", ps + "hat/status": "Discharging"}, none},
		"virtual machine":       {laptop(map[string]string{chassis: "1"}), none},
		"only a mouse":          {map[string]string{chassis: "10", ps + "hid/type": "Battery", ps + "hid/scope": "Device", ps + "hid/status": "Discharging"}, none},
		"battery taken out":     {laptop(map[string]string{ps + "BAT0/present": "0"}), none},
		"ARM laptop":            {map[string]string{"proc/device-tree/chassis-type": "laptop\x00", ps + "b/type": "Battery", ps + "b/status": "Discharging"}, Power{Laptop: true, OnBattery: true, Percent: -1}},
		"near switching off":    {laptop(map[string]string{ps + "AC/online": "1", zone + "temp": "103000", zone + "trip_point_0_type": "critical", zone + "trip_point_0_temp": "105000"}), Power{Laptop: true, Percent: 63, Hot: true}},
		"busy and warm":         {laptop(map[string]string{ps + "AC/online": "1", zone + "temp": "97000", zone + "trip_point_0_type": "critical", zone + "trip_point_0_temp": "105000"}), Power{Laptop: true, Percent: 63}},
		"over a passive limit":  {laptop(map[string]string{ps + "AC/online": "1", zone + "temp": "97000", zone + "trip_point_0_type": "passive", zone + "trip_point_0_temp": "95000"}), Power{Laptop: true, Percent: 63}},
		"limit that is not one": {laptop(map[string]string{ps + "AC/online": "1", zone + "temp": "45000", zone + "trip_point_0_type": "critical", zone + "trip_point_0_temp": "0"}), Power{Laptop: true, Percent: 63}},
	} {
		if got := linuxPower(sysTree(t, c.files)); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

func TestParsePmsetBatt(t *testing.T) {
	for name, c := range map[string]struct {
		out  string
		want Power
	}{
		"on battery": {"Now drawing from 'Battery Power'\n -InternalBattery-0 (id=4653155)\t85%; discharging; 4:31 remaining present: true\n", Power{Laptop: true, OnBattery: true, Percent: 85}},
		"plugged in": {"Now drawing from 'AC Power'\n -InternalBattery-0 (id=4653155)\t100%; charged; 0:00 remaining present: true\n", Power{Laptop: true, Percent: 100}},
		"Mac mini":   {"Now drawing from 'AC Power'\n", Power{Percent: -1}},
		"UPS":        {"Now drawing from 'UPS Power'\n -Back-UPS ES 700G (id=1)\t96%; discharging; 0:40 remaining present: true\n", Power{Percent: -1}},
		"nothing":    {"", Power{Percent: -1}},
	} {
		if got := parsePmsetBatt(c.out); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

func TestParseThermalPressure(t *testing.T) {
	for out, want := range map[string]bool{"com.apple.system.thermalpressurelevel 0\n": false, "com.apple.system.thermalpressurelevel 1\n": false,
		"com.apple.system.thermalpressurelevel 2\n": true, "com.apple.system.thermalpressurelevel 4": true, "": false, "failed 3": false} {
		if parseThermalPressure(out) != want {
			t.Errorf("%q: %v", out, !want)
		}
	}
}

func TestProgramsSeesThisTest(t *testing.T) {
	for _, args := range Programs() {
		if len(args) > 0 && filepath.Base(args[0]) == filepath.Base(os.Args[0]) {
			return
		}
	}
	t.Error("the running test is not in the list")
}
