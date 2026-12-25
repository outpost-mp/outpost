package platform

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ProgramsEvery is how often Programs may be asked.
const ProgramsEvery = 10 * time.Second

// Programs lists the path of every running program whose path this account may see.
func Programs() [][]string {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	var out [][]string
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	buf := make([]uint16, 4096)
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if e.ProcessID == 0 {
			continue
		}
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, e.ProcessID)
		if err != nil {
			continue
		}
		n := uint32(len(buf))
		if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) == nil {
			out = append(out, []string{windows.UTF16ToString(buf[:n])})
		}
		windows.CloseHandle(h)
	}
	return out
}
