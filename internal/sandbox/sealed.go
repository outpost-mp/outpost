package sandbox

import (
	"io"
	"net"
	"net/netip"
	"os"
)

// The sealed space runs a program that nobody here wrote and nobody checked, such as an MCP server from
// npm or PyPI. It is a different thing from the command sandbox (Wrap), which runs a project's own code:
//
//   - it holds none of the machine's files but /usr and what comes with it, not even the job folder;
//   - its network is empty but for one listener per site an admin listed, and the node holds the other
//     end of each (internal/gate);
//   - it sees no other process and shares no memory, keys or host name with one;
//   - memory and process count are limited for all of it together (sealed_cgroup_linux.go);
//   - every layer is required. A machine that lacks one cannot run it, there is no weaker mode.

// Places inside a sealed space.
const (
	SealedApp     = "/app"     // the program's own files, read-only
	SealedRuntime = "/runtime" // the language runtime when it is not in /usr, read-only
	SealedOut     = "/out"     // an install writes here
	SealedScratch = "/tmp"     // memory only, gone with the program
)

// SealedExit is one place the program may connect to: a name or an address, and a port.
type SealedExit struct {
	Name string
	Addr netip.Addr
	Port uint16
}

// SealedSpec says what to run.
type SealedSpec struct {
	App     string // host folder shown at SealedApp, "" for none
	Runtime string // host folder shown at SealedRuntime, "" for none
	// Out is a host folder shown writable at SealedOut, "" for none. Only the size of each file is limited, and
	// the program can leave links, pipes and set-id files there: the caller watches the total and checks every
	// entry with lstat before anything uses the folder.
	Out     string
	Exits   []SealedExit
	Scratch int64    // size of SealedScratch in bytes
	Files   int64    // largest file the program may write
	Group   *os.File // the run's cgroup folder (SealedGroup.Dir)

	Argv []string // Argv[0] is a path inside the space
	Dir  string
	Env  []string // all of the program's environment; may hold its secret
}

// SealedProc is a program running in a sealed space.
type SealedProc struct {
	Stdin          io.WriteCloser
	Stdout, Stderr io.ReadCloser
	Listeners      []net.Listener        // one for each of the spec's exits, in order
	Names          net.PacketConn        // name lookups arrive here
	Addrs          map[string]netip.Addr // the address inside of each listed name

	proc *os.Process
	life *os.File
}
