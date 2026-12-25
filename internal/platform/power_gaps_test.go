package platform

import "testing"

func TestLinuxPowerOddBatteries(t *testing.T) {
	const ps, zone, hotter = "sys/class/power_supply/", "sys/class/thermal/thermal_zone0/", "sys/class/thermal/thermal_zone1/"
	laptop := func(more map[string]string) map[string]string {
		m := map[string]string{"sys/class/dmi/id/chassis_type": "10", ps + "BAT0/type": "Battery", ps + "BAT0/status": "Discharging", ps + "BAT0/capacity": "63",
			ps + "ZAC/type": "Mains", ps + "ZAC/online": "0"}
		for k, v := range more {
			m[k] = v
		}
		return m
	}
	on := func(p int) Power { return Power{Laptop: true, OnBattery: true, Percent: p} }
	for name, c := range map[string]struct {
		files map[string]string
		want  Power
	}{
		"first battery drains, second waits": {laptop(map[string]string{ps + "BAT1/type": "Battery", ps + "BAT1/status": "Unknown", ps + "BAT1/capacity": "20"}), on(63)},
		"an empty battery":                   {laptop(map[string]string{ps + "BAT0/capacity": "0", ps + "BAT1/type": "Battery", ps + "BAT1/status": "Not charging", ps + "BAT1/capacity": "20"}), on(0)},
		"more than full":                     {laptop(map[string]string{ps + "BAT0/capacity": "104"}), on(100)},
		"a charge that is no number":         {laptop(map[string]string{ps + "BAT0/capacity": "high"}), on(-1)},
		"no status at all":                   {laptop(map[string]string{ps + "BAT0/status": ""}), Power{Unknown: true, Percent: -1}},
		"plugged in, no status yet":          {laptop(map[string]string{ps + "BAT0/status": "Unknown", ps + "ZAC/online": "1"}), Power{Laptop: true, Percent: 63}},
		"two chargers, the first in use":     {laptop(map[string]string{ps + "ZAC/online": "1", ps + "ZUSB/type": "USB", ps + "ZUSB/online": "0"}), Power{Laptop: true, Percent: 63}},
		"the second zone is hot": {laptop(map[string]string{zone + "temp": "", hotter + "temp": "102000", hotter + "trip_point_0_type": "passive", hotter + "trip_point_0_temp": "90000",
			hotter + "trip_point_1_type": "critical", hotter + "trip_point_1_temp": "105000"}), Power{Laptop: true, OnBattery: true, Percent: 63, Hot: true}},
		"a limit of exactly 70 degrees": {laptop(map[string]string{zone + "temp": "67000", zone + "trip_point_0_type": "critical", zone + "trip_point_0_temp": "70000"}), Power{Laptop: true, OnBattery: true, Percent: 63, Hot: true}},
		"a sensor that reads nothing":   {laptop(map[string]string{zone + "temp": "0", zone + "trip_point_0_type": "critical", zone + "trip_point_0_temp": "-5000"}), on(63)},
	} {
		if got := linuxPower(sysTree(t, c.files)); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

func TestParsePmsetBattOddBatteries(t *testing.T) {
	for name, c := range map[string]struct {
		out  string
		want Power
	}{
		"taken out":              {"Now drawing from 'AC Power'\n -InternalBattery-0 (id=1)\t85%; discharging present: false\n", Power{Percent: -1}},
		"no charge said yet":     {"Now drawing from 'Battery Power'\n -InternalBattery-0 (id=1)\t(no estimate) present: true\n", Power{Laptop: true, OnBattery: true, Percent: -1}},
		"two, the first counts":  {"Now drawing from 'Battery Power'\n -InternalBattery-0 (id=1)\t0%; present: true\n -InternalBattery-1 (id=2)\t90%; present: true\n", Power{Laptop: true, OnBattery: true, Percent: 0}},
		"a UPS beside it":        {"Now drawing from 'AC Power'\n -Back-UPS (id=1)\t96%; present: true\n -InternalBattery-0 (id=2)\t40%; present: true\n", Power{Laptop: true, Percent: 40}},
		"desktop, battery power": {"Now drawing from 'Battery Power'\n", Power{Percent: -1}},
	} {
		if got := parsePmsetBatt(c.out); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}
