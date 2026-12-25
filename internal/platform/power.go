package platform

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Power is what a laptop says about its battery and its heat.
type Power struct {
	Unknown   bool // it could not be read this time; nothing below means anything
	Laptop    bool // a machine that is carried around and has a battery of its own; everything below is false without it
	OnBattery bool // it runs on that battery now
	Percent   int  // charge, 0 to 100; -1 = unknown
	Hot       bool // it is slowing itself down hard, or is close to switching itself off, because of heat
}

// A battery alone does not make a laptop: Windows and macOS list a UPS on a USB cable as one, a wireless mouse has one,
// and a small board can carry a battery as its UPS. So the machine itself must say that it is a portable one.

// linuxPower reads /sys (root is "/" outside tests).
func linuxPower(root string) Power {
	if !linuxPortable(root) {
		return Power{Percent: -1}
	}
	p := Power{Percent: -1}
	var plugged, draining, told bool
	dirs, _ := filepath.Glob(filepath.Join(root, "sys/class/power_supply/*"))
	for _, d := range dirs {
		if sysText(d, "scope") == "Device" { // the battery of a mouse or a headset
			continue
		}
		switch sysText(d, "type") {
		case "Battery":
			if sysText(d, "present") == "0" {
				continue
			}
			p.Laptop = true
			status := sysText(d, "status")
			draining = draining || status == "Discharging"
			told = told || status != "" && status != "Unknown"
			if v, err := strconv.Atoi(sysText(d, "capacity")); err == nil && p.Percent < 0 {
				p.Percent = min(max(v, 0), 100)
			}
		case "UPS", "":
		default: // Mains, USB, Wireless: a charger
			plugged = plugged || sysText(d, "online") == "1"
		}
	}
	if !p.Laptop {
		return Power{Percent: -1}
	}
	if !plugged && !told { // for a moment after waking up, or while two batteries take turns
		return Power{Unknown: true, Percent: -1}
	}
	p.OnBattery = draining && !plugged // a weak charger also lets the battery drain: that is still plugged in
	p.Hot = linuxHot(root)
	return p
}

func sysText(elem ...string) string {
	b, err := os.ReadFile(filepath.Join(elem...))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimRight(string(b), "\x00\n"))
}

// linuxPortable reads the kind of case from the firmware (SMBIOS numbers) or, on ARM machines, the device tree.
func linuxPortable(root string) bool {
	switch sysText(root, "sys/class/dmi/id/chassis_type") {
	case "8", "9", "10", "14", "30", "31", "32": // portable, laptop, notebook, sub notebook, tablet, convertible, detachable
		return true
	}
	switch sysText(root, "proc/device-tree/chassis-type") {
	case "laptop", "convertible", "detachable", "tablet":
		return true
	}
	return false
}

// hotMargin is how close to the temperature at which the kernel switches the machine off counts as hot. Laptops run
// near their processor's own limit for hours under a model and slow down a little; that is normal and not meant here.
const hotMargin = 3000 // thousandths of a degree

func linuxHot(root string) bool {
	zones, _ := filepath.Glob(filepath.Join(root, "sys/class/thermal/thermal_zone*"))
	for _, z := range zones {
		temp, err := strconv.Atoi(sysText(z, "temp"))
		if err != nil || temp <= 0 {
			continue
		}
		trips, _ := filepath.Glob(filepath.Join(z, "trip_point_*_type"))
		for _, t := range trips {
			if sysText(t) != "critical" {
				continue
			}
			// Below 70 degrees it is the limit of a battery or a radio, or not a real one.
			if crit, err := strconv.Atoi(sysText(strings.TrimSuffix(t, "_type") + "_temp")); err == nil && crit >= 70000 && temp >= crit-hotMargin {
				return true
			}
		}
	}
	return false
}

var (
	pmsetPctRe  = regexp.MustCompile(`(\d+)%`)
	notifyutilR = regexp.MustCompile(`(?m)^com\.apple\.system\.thermalpressurelevel\s+(\d+)\s*$`)
)

// parsePmsetBatt reads `pmset -g batt`. A Mac laptop lists its battery as InternalBattery; a UPS has another name.
func parsePmsetBatt(out string) Power {
	p := Power{Percent: -1}
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "InternalBattery") || strings.Contains(line, "present: false") {
			continue
		}
		p.Laptop = true
		if m := pmsetPctRe.FindStringSubmatch(line); m != nil && p.Percent < 0 {
			v, _ := strconv.Atoi(m[1])
			p.Percent = min(v, 100)
		}
	}
	p.OnBattery = p.Laptop && strings.Contains(out, "drawing from 'Battery Power'")
	return p
}

// parseThermalPressure reads `notifyutil -g com.apple.system.thermalpressurelevel`: 0 is normal, 1 a little warm, 2 and
// more mean that macOS holds the machine back hard.
func parseThermalPressure(out string) (hot bool) {
	m := notifyutilR.FindStringSubmatch(out)
	if m == nil {
		return false
	}
	v, _ := strconv.Atoi(m[1])
	return v >= 2
}
