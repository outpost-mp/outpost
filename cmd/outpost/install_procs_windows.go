//go:build windows

package main

import (
	"net/http"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// eachOutpost calls f with every running Outpost program this account may look at, and its command line.
func eachOutpost(f func(pid uint32, args []string)) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return
	}
	defer windows.CloseHandle(snap)
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if !strings.HasPrefix(strings.ToLower(windows.UTF16ToString(e.ExeFile[:])), "outpost") {
			continue
		}
		if args := processArgs(e.ProcessID); len(args) > 0 {
			f(e.ProcessID, args)
		}
	}
}

// processArgs is the command line of a process; nil when it cannot be read.
func processArgs(pid uint32) []string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(h)
	buf := make([]uint64, 9000) // a command line has at most 32767 letters of two bytes; 8-byte items keep the header aligned
	size := uint32(len(buf) * 8)
	if err := windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation, unsafe.Pointer(&buf[0]), size, &size); err != nil {
		return nil
	}
	args, err := windows.DecomposeCommandLine((*windows.NTUnicodeString)(unsafe.Pointer(&buf[0])).String())
	if err != nil {
		return nil
	}
	return args
}

// endTrays ends the tray icons of the node in data (trayOf says which) and waits until they are gone.
func endTrays(data string, all bool) (ended int) {
	eachOutpost(func(pid uint32, args []string) {
		if !trayOf(args, data, defaultDataDir("node"), all) {
			return
		}
		h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, pid)
		if err != nil {
			return
		}
		defer windows.CloseHandle(h)
		if windows.TerminateProcess(h, 0) == nil {
			_, _ = windows.WaitForSingleObject(h, 5000)
			ended++
		}
	})
	return ended
}

// nodeRuns reports whether a node process for data is running.
func nodeRuns(data string) (found bool) {
	eachOutpost(func(_ uint32, args []string) {
		if len(args) > 1 && args[1] == "node" {
			d := installedNodeData(args[1:])
			if d == "" {
				d = defaultDataDir("node")
			}
			found = found || strings.EqualFold(d, filepath.Clean(data))
		}
	})
	return found
}

// quitUserNode asks a node running from an earlier per-user install to quit, after its tray, which would start it
// again. It reports whether either of them ran.
func quitUserNode(data string) bool {
	ran := endTrays(data, false) > 0
	t := &trayApp{dataDir: data, client: &http.Client{Timeout: 4 * time.Second}}
	if _, err := t.call("POST", "/quit"); err == nil {
		ran = true
		for end := time.Now().Add(20 * time.Second); nodeRuns(data) && time.Now().Before(end); {
			time.Sleep(250 * time.Millisecond)
		}
	}
	return ran
}

// installedService is the command line of the installed service: the program and its arguments. nil without a service.
// It asks only for what every signed-in account may read (serviceSDDL).
func installedService() []string {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return nil
	}
	defer windows.CloseServiceHandle(m)
	name, _ := windows.UTF16PtrFromString(serviceName)
	h, err := windows.OpenService(m, name, windows.SERVICE_QUERY_CONFIG)
	if err != nil {
		return nil
	}
	defer windows.CloseServiceHandle(h)
	buf := make([]uint64, 1024) // 8 KB is the most Windows returns
	need := uint32(0)
	c := (*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&buf[0]))
	if err := windows.QueryServiceConfig(h, c, uint32(len(buf)*8), &need); err != nil {
		return nil
	}
	args, err := windows.DecomposeCommandLine(windows.UTF16PtrToString(c.BinaryPathName))
	if err != nil {
		return nil
	}
	return args
}

// signInCommand is what Windows runs for Outpost when this person signs in; nil without one.
func signInCommand() []string {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	s, _, err := k.GetStringValue("Outpost")
	if err != nil {
		return nil
	}
	args, err := windows.DecomposeCommandLine(s)
	if err != nil {
		return nil
	}
	return args
}

// installedNode is the program and the data folder of the node installed on this PC ("" for what is not known): the
// service's, else the one this person's sign-in entry starts.
func installedNode() (exe, data string) {
	for _, args := range [][]string{installedService(), signInCommand()} {
		if len(args) < 2 {
			continue
		}
		if d := installedNodeData(args[1:]); d != "" {
			return filepath.Clean(args[0]), d
		}
	}
	return "", ""
}
