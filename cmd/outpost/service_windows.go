//go:build windows

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// The "Outpost Node" Windows service (0.7). The service process is only a
// launcher: it runs `outpost node` as a child (the newest installed copy,
// the same handover as the per-user launcher), restarts it after an update
// (exit code relaunchExitCode), and stops the service when the child exits
// with exitQuitService (Quit from the tray icon). The child runs inside a job
// object, so llama-server and any running commands die with it.

const (
	serviceName    = "OutpostNode"
	serviceDisplay = "Outpost Node"
)

// runService is `outpost service --data DIR`, started by the service manager.
func runService(args []string) error {
	fsf := flag.NewFlagSet("service", flag.ExitOnError)
	data := fsf.String("data", defaultDataDir("node"), "the node's data directory")
	_ = fsf.Parse(args)
	if ok, _ := svc.IsWindowsService(); !ok {
		return errors.New("`outpost service` is started by Windows; to install it run `outpost install node` from an Administrator PowerShell")
	}
	if lf, err := openRotating(nodeLogPath(*data), logMaxBytes); err == nil {
		log.SetOutput(lf)
		serviceLog = lf
	}
	return svc.Run(serviceName, &nodeService{data: *data})
}

type nodeService struct{ data string }

// serviceLog is the service's rotating node.log, shared with the child's output.
var serviceLog *rotatingFile

func (s *nodeService) Execute(_ []string, req <-chan svc.ChangeRequest, st chan<- svc.Status) (bool, uint32) {
	st <- svc.Status{State: svc.StartPending}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { s.loop(stop); close(done) }()
	st <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case <-done: // the child asked to quit
			st <- svc.Status{State: svc.StopPending}
			return false, 0
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				st <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				st <- svc.Status{State: svc.StopPending}
				close(stop)
				select {
				case <-done:
				case <-time.After(20 * time.Second):
				}
				return false, 0
			}
		}
	}
}

func (s *nodeService) loop(stop <-chan struct{}) {
	agentDir := filepath.Join(s.data, "agent")
	ensureProgramFolderLocked(s.data) // after the service reports Running: the manager only waits 30 s to start
	// The child's output comes back through a pipe and goes into the
	// service's own rotating node.log, so only one process writes that file
	// (Windows cannot rename a file another process holds open).
	var logf io.Writer = io.Discard
	if serviceLog != nil {
		logf = serviceLog
	}
	pick := newStartPicker(agentDir)
	for {
		c, ok := pick.next()
		if !ok {
			log.Printf("service: no installed version could be started; trying them all again")
		}
		log.Printf("service: starting %s node", c.path)
		cmd := exec.Command(c.path, "node", "--data", s.data)
		cmd.Stdout, cmd.Stderr = logf, logf
		cmd.Env = append(os.Environ(), "OUTPOST_CHILD=1", "OUTPOST_SERVICE=1", "OUTPOST_LOG_FILE=")
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
		job := newKillOnCloseJob()
		if err := cmd.Start(); err != nil {
			log.Printf("service: the node could not be started: %v", explainErr(err))
			job.close() // nothing was started in it; without this each failed start kept a handle open
			pick.failed(c)
		} else {
			pick.started(c)
			job.add(cmd)
			exited := make(chan error, 1)
			go func() { exited <- cmd.Wait() }()
			select {
			case <-stop:
				job.close() // kills the node and everything it started
				<-exited
				return
			case err := <-exited:
				job.close()
				var ee *exec.ExitError
				if errors.As(err, &ee) && ee.ExitCode() == exitQuitService {
					return
				}
				if errors.As(err, &ee) && ee.ExitCode() == relaunchExitCode {
					pick.reset()
					continue // an update was installed; start the newest copy
				}
				log.Printf("service: node exited: %v", explainErr(err))
			}
		}
		select {
		case <-stop:
			return
		case <-time.After(launchRetryWait):
		}
	}
}

// ---- job object: closing it kills the node and its children ----

type killJob struct{ h windows.Handle }

func newKillOnCloseJob() *killJob {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return &killJob{}
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(h)
		return &killJob{}
	}
	return &killJob{h: h}
}

func (j *killJob) add(cmd *exec.Cmd) { _ = j.addPID(cmd.Process.Pid) }

func (j *killJob) addPID(pid int) error {
	if j.h == 0 {
		return errors.New("Windows made no job object")
	}
	ph, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(ph)
	return windows.AssignProcessToJobObject(j.h, ph)
}

func (j *killJob) close() {
	if j.h != 0 {
		windows.CloseHandle(j.h)
		j.h = 0
	}
}

// ---- install / uninstall ----

func isElevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

// installService registers (or updates) the service and starts it.
func installService(exe, data string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("opening the service manager: %w", err)
	}
	defer m.Disconnect()
	cfg := mgr.Config{DisplayName: serviceDisplay, StartType: mgr.StartAutomatic,
		Description: "Outpost node: runs local AI models and jobs for the Outpost controller."}
	s, err := m.OpenService(serviceName)
	if err == nil {
		stopService(s)
		cur, cerr := s.Config()
		if cerr == nil {
			cur.BinaryPathName = serviceCommand(exe, data)
			cur.DisplayName, cur.StartType, cur.Description = cfg.DisplayName, cfg.StartType, cfg.Description
			err = s.UpdateConfig(cur)
		} else {
			err = cerr
		}
	} else {
		s, err = m.CreateService(serviceName, exe, cfg, "service", "--data", data)
	}
	if err != nil {
		return fmt.Errorf("registering the service: %w", err)
	}
	defer s.Close()
	if err := setServiceDACL(s.Handle); err != nil {
		fmt.Printf("Could not let signed-in users start the service from the tray (%v); use `sc start %s` as administrator after Quit.\n", err, serviceName)
	}
	_ = s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
		{Type: mgr.ServiceRestart, Delay: time.Minute},
	}, 86400)
	return s.Start()
}

// serviceSDDL is the service's access list: SYSTEM and Administrators keep the
// Windows defaults, and interactive (signed-in) users may also start and stop
// it (RP, WP), so Start in the tray works after Quit without an admin prompt.
// Anyone signed in could already stop the node with Quit in the tray.
const serviceSDDL = "D:(A;;CCLCSWRPWPDTLOCRRC;;;SY)(A;;CCDCLCSWRPWPDTLOCRSDRCWDWO;;;BA)(A;;CCLCSWRPWPLOCRRC;;;IU)(A;;CCLCSWLOCRRC;;;SU)"

func setServiceDACL(h windows.Handle) error {
	sd, err := windows.SecurityDescriptorFromString(serviceSDDL)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetSecurityInfo(h, windows.SE_SERVICE, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

// startServiceAsUser starts the service with only the start right, which
// installService grants to signed-in users (no admin needed).
func startServiceAsUser() error {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return fmt.Errorf("opening the service manager: %w", err)
	}
	defer windows.CloseServiceHandle(m)
	name, _ := windows.UTF16PtrFromString(serviceName)
	h, err := windows.OpenService(m, name, windows.SERVICE_START)
	if err != nil {
		return fmt.Errorf("opening the %s service (run `sc start %s` as administrator, or reinstall from an Administrator PowerShell): %w", serviceName, serviceName, err)
	}
	defer windows.CloseServiceHandle(h)
	if err := windows.StartService(h, 0, nil); err != nil && err != windows.ERROR_SERVICE_ALREADY_RUNNING {
		return fmt.Errorf("starting the %s service: %w", serviceName, err)
	}
	return nil
}

func stopService(s *mgr.Service) {
	// The service gives its node 20 s to end. An error may mean that it is stopping already, so its state decides.
	_, _ = s.Control(svc.Stop)
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
		if st, err := s.Query(); err != nil || st.State == svc.Stopped || st.State == svc.Running && st.Accepts&svc.AcceptStop == 0 {
			return
		}
	}
}

// stopInstalledService stops the service if it runs, and reports whether it exists.
func stopInstalledService() bool {
	m, err := mgr.Connect()
	if err != nil {
		return false
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return false
	}
	defer s.Close()
	stopService(s)
	return true
}

func uninstallNodeWindows() error {
	if !isElevated() {
		return errors.New("run this from an Administrator PowerShell")
	}
	_, data := installedNode() // before the entries that say it are gone
	if data == "" {
		data = defaultDataDir("node")
	}
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if s, err := m.OpenService(serviceName); err == nil {
		stopService(s)
		err = s.Delete()
		s.Close()
		if err != nil {
			return err
		}
		fmt.Println("Removed the Outpost Node service.")
	} else {
		fmt.Println("The Outpost Node service is not installed.")
	}
	removeRunKey()
	quitUserNode(data)   // a per-user node and the tray that keeps it running
	endTrays(data, true) // the icons of a service that is gone now
	if nodeRuns(data) {
		fmt.Println("An Outpost node is still running on this PC. It stops when its window is closed or the person who started it signs out.")
	}
	removeStartMenuEntry(true)
	removeStartMenuEntry(false)
	_ = hiddenCmd("netsh", peerFirewallDeleteArgs()...).Run()
	fmt.Println("The data folder and models were kept.")
	return nil
}

// addDefenderExclusion excludes the Outpost folder from Microsoft Defender
// scans so web-UI updates are not blocked. Failure is not fatal.
func addDefenderExclusion(dir string) {
	fmt.Printf("Adding a Microsoft Defender exclusion for %s.\n"+
		"  Why: Defender sometimes blocks or deletes a freshly downloaded, unsigned exe during an update.\n"+
		"  Undo: Remove-MpPreference -ExclusionPath %s\n", dir, psQuote(dir))
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"Add-MpPreference -ExclusionPath "+psQuote(dir)).CombinedOutput()
	if err != nil {
		fmt.Printf("  Could not add it (%v). If updates get blocked, run in an admin PowerShell:\n  Add-MpPreference -ExclusionPath %s\n", err, psQuote(dir))
		_ = out
	}
}
