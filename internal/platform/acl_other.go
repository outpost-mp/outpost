//go:build !windows

package platform

// Stubs: the access lists above are for the Windows node only.

func ICACLS(args ...string) error { return nil }

func CurrentUserSID() (string, error) { return "", nil }

func OwnerTrusted(path string, extra ...string) bool { return true }
