package platform

import (
	"context"
	"os/exec"
	"time"
)

// PowerEvery is longer here than elsewhere: each reading starts two programs.
const PowerEvery = 20 * time.Second

// ReadPower reads the battery and the heat of this Mac.
func ReadPower() Power {
	batt := macText("/usr/bin/pmset", "-g", "batt")
	if batt == "" {
		return Power{Unknown: true, Percent: -1}
	}
	p := parsePmsetBatt(batt)
	if p.Laptop {
		p.Hot = parseThermalPressure(macText("/usr/bin/notifyutil", "-g", "com.apple.system.thermalpressurelevel"))
	}
	return p
}

func macText(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return string(out)
}
