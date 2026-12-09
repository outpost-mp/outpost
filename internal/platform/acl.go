package platform

// Access lists for the Windows node's data folder (C:\ProgramData\outpost). The argument builders are
// plain functions so their text is tested on every system; only running icacls is Windows-specific.

// Well-known SIDs, in the form icacls takes (a leading * means "this is a SID, not a name"), so the
// rules do not depend on the language of the Windows installation.
const (
	SIDSystem = "*S-1-5-18"
	SIDAdmins = "*S-1-5-32-544"
	SIDUsers  = "*S-1-5-32-545"
)

// LockTreeArgs makes dir and everything under it writable and readable by SYSTEM and Administrators
// only: it cuts the folder off from the permissions it inherited from C:\ProgramData (where every local
// account may create files) and grants full control to the two trusted groups, inherited by all
// children.
func LockTreeArgs(dir string) []string {
	return []string{dir, "/inheritance:r", "/grant:r", SIDSystem + ":(OI)(CI)F", SIDAdmins + ":(OI)(CI)F"}
}

// LockTreeForUserArgs is LockTreeArgs for a node that runs as one person (a per-user install): that person
// keeps full control too. sid is the person's SID, with or without the leading *.
func LockTreeForUserArgs(dir, sid string) []string {
	if len(sid) > 0 && sid[0] != '*' {
		sid = "*" + sid
	}
	return append(LockTreeArgs(dir), sid+":(OI)(CI)F")
}

// GrantArgs adds one access rule for sid on path, for example GrantArgs(p, SIDUsers, "(RX)").
// sid is a SID string such as "S-1-5-21-..." or one of the SID constants above.
func GrantArgs(path, sid, perm string) []string {
	if len(sid) > 0 && sid[0] != '*' {
		sid = "*" + sid
	}
	return []string{path, "/grant", sid + ":" + perm}
}

// RemoveArgs takes away every grant that sid has on path (icacls /remove:g).
func RemoveArgs(path, sid string) []string {
	if len(sid) > 0 && sid[0] != '*' {
		sid = "*" + sid
	}
	return []string{path, "/remove:g", sid}
}

// SetOwnerArgs makes sid the owner of dir and everything under it, continuing past errors.
func SetOwnerArgs(dir, sid string) []string {
	return []string{dir, "/setowner", sid, "/T", "/C"}
}

// ResetTreeArgs replaces every rule on dir and everything under it with the rules inherited from its
// parent (icacls /reset), continuing past errors. It removes explicit rules that another account set,
// which /grant:r alone keeps (/grant:r replaces only the named accounts' rules).
func ResetTreeArgs(dir string) []string {
	return []string{dir, "/reset", "/T", "/C"}
}
