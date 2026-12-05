//go:build windows

package platform

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// ICACLS runs icacls.exe with the arguments, without a console window, and returns its output on failure.
func ICACLS(args ...string) error {
	exe := filepath.Join(os.Getenv("SystemRoot"), "System32", "icacls.exe")
	if os.Getenv("SystemRoot") == "" {
		exe = "icacls.exe"
	}
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("icacls %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// CurrentUserSID is the SID of the account this process runs as, for example the person who ran the
// installer from an elevated PowerShell.
func CurrentUserSID() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
}

// OwnerTrusted reports whether the file's owner is SYSTEM, the Administrators group, TrustedInstaller or one
// of the extra SIDs (the person who installed the node). A file left in the node's folder by an ordinary
// account is owned by that account, whatever its permissions say now, because an owner can always change them.
func OwnerTrusted(path string, extra ...string) bool {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return false
	}
	trusted := append([]string{"S-1-5-18", "S-1-5-32-544", "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"}, extra...)
	for _, s := range trusted {
		if want, err := windows.StringToSid(s); err == nil && windows.EqualSid(owner, want) {
			return true
		}
	}
	return false
}
