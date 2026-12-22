//go:build !linux || (!amd64 && !arm64)

package sandbox

import (
	"errors"
	"os"
)

var errSealed = errors.New("programs can only be sealed off on Linux (amd64 or arm64)")

// StartSealed is only possible on Linux.
func StartSealed(*SealedSpec) (*SealedProc, error) { return nil, errSealed }

// StartUnlimited is only possible on Linux.
func StartUnlimited(*SealedSpec) (*SealedProc, error) { return nil, errSealed }

// Wait never has anything to wait for here.
func (p *SealedProc) Wait() int { return -1 }

// Kill has nothing to stop here.
func (p *SealedProc) Kill() {}

// SealedLimits, SealedGroups and SealedGroup: see sealed_cgroup_linux.go.
type (
	SealedLimits struct {
		Memory    int64
		Processes int
	}
	SealedGroups struct{}
	SealedGroup  struct{ Dir *os.File }
)

// OpenSealedGroups is only possible on Linux.
func OpenSealedGroups() (*SealedGroups, error) { return nil, errSealed }

// New is only possible on Linux.
func (g *SealedGroups) New(string, SealedLimits) (*SealedGroup, error) { return nil, errSealed }

// OutOfMemory reports false here.
func (g *SealedGroup) OutOfMemory() bool { return false }

// Remove has nothing to remove here.
func (g *SealedGroup) Remove() error { return nil }

// TrySealed says why this machine cannot run a sealed program.
func TrySealed(*SealedGroups) error { return errSealed }
