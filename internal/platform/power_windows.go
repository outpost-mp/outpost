package platform

import (
	"syscall"
	"time"
	"unsafe"
)

// PowerEvery is how often ReadPower may be asked.
const PowerEvery = 5 * time.Second

var (
	procGetSystemPowerStatus = kernel32.NewProc("GetSystemPowerStatus")
	powrprof                 = syscall.NewLazyDLL("powrprof.dll")
	procPlatformRole         = powrprof.NewProc("PowerDeterminePlatformRoleEx")
)

// systemPowerStatus is SYSTEM_POWER_STATUS.
type systemPowerStatus struct {
	ACLineStatus, BatteryFlag, BatteryLifePercent, SystemStatusFlag byte
	BatteryLifeTime, BatteryFullLifeTime                            uint32
}

// ReadPower reads the battery of this machine. Windows has no reading of heat that is right on most machines and open
// to a normal account, so Hot is never set.
func ReadPower() Power {
	none := Power{Percent: -1}
	if procPlatformRole.Find() != nil || procGetSystemPowerStatus.Find() != nil {
		return none
	}
	// 2 is POWER_PLATFORM_ROLE_V2. A desktop with a UPS on USB has a battery for Windows, but stays a desktop.
	if role, _, _ := procPlatformRole.Call(2); role != 2 && role != 8 { // PlatformRoleMobile, PlatformRoleSlate
		return none
	}
	var s systemPowerStatus
	if r, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&s))); r == 0 || s.BatteryFlag == 255 || s.ACLineStatus == 255 {
		return Power{Unknown: true, Percent: -1}
	}
	if s.BatteryFlag&128 != 0 { // no battery
		return none
	}
	p := Power{Laptop: true, OnBattery: s.ACLineStatus == 0, Percent: -1}
	if s.BatteryLifePercent <= 100 {
		p.Percent = int(s.BatteryLifePercent)
	}
	return p
}
