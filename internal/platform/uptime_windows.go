package platform

import "time"

var procGetTickCount64 = kernel32.NewProc("GetTickCount64")

// MachineUptime is how long ago Windows started, time asleep included. 0 = unknown.
func MachineUptime() time.Duration {
	if procGetTickCount64.Find() != nil {
		return 0
	}
	ms, _, _ := procGetTickCount64.Call()
	return time.Duration(ms) * time.Millisecond
}
