package platform

import (
	"strings"
	"testing"
)

func TestLockTreeArgs(t *testing.T) {
	got := strings.Join(LockTreeArgs(`C:\ProgramData\outpost`), " ")
	want := `C:\ProgramData\outpost /inheritance:r /grant:r *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	// No rule may name Users, Everyone or Authenticated Users: only SYSTEM and Administrators write here.
	for _, bad := range []string{"S-1-5-32-545", "S-1-1-0", "S-1-5-11", "S-1-5-4"} {
		if strings.Contains(got, bad) {
			t.Errorf("the lock grants %s", bad)
		}
	}
}

func TestGrantArgs(t *testing.T) {
	if got := strings.Join(GrantArgs(`C:\x`, SIDUsers, "(RX)"), " "); got != `C:\x /grant *S-1-5-32-545:(RX)` {
		t.Errorf("got %s", got)
	}
	if got := GrantArgs(`C:\x`, "S-1-5-21-1-2-3-1001", "(R)")[2]; got != "*S-1-5-21-1-2-3-1001:(R)" {
		t.Errorf("a bare SID must get the * prefix, got %s", got)
	}
}

func TestRemoveAndOwnerArgs(t *testing.T) {
	if got := strings.Join(RemoveArgs(`C:\x`, SIDUsers), " "); got != `C:\x /remove:g *S-1-5-32-545` {
		t.Errorf("got %s", got)
	}
	if got := strings.Join(SetOwnerArgs(`C:\x`, SIDAdmins), " "); got != `C:\x /setowner *S-1-5-32-544 /T /C` {
		t.Errorf("got %s", got)
	}
}

func TestResetTreeArgs(t *testing.T) {
	if got := strings.Join(ResetTreeArgs(`C:\x`), " "); got != `C:\x /reset /T /C` {
		t.Errorf("got %s", got)
	}
}

// A per-user install: the person keeps full control next to SYSTEM and Administrators, and nobody else gets a rule.
func TestLockTreeForUserArgs(t *testing.T) {
	for _, sid := range []string{"S-1-5-21-1-2-3-1001", "*S-1-5-21-1-2-3-1001"} {
		got := strings.Join(LockTreeForUserArgs(`C:\ProgramData\outpost`, sid), " ")
		want := `C:\ProgramData\outpost /inheritance:r /grant:r *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F *S-1-5-21-1-2-3-1001:(OI)(CI)F`
		if got != want {
			t.Fatalf("got  %s\nwant %s", got, want)
		}
	}
	if len(LockTreeArgs(`C:\x`)) != 5 {
		t.Error("LockTreeForUserArgs must not change what LockTreeArgs returns")
	}
}
