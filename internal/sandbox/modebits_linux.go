//go:build linux

package sandbox

// No setuid or setgid files. A sandboxed command runs as the node's account and may change the mode of that
// account's files wherever it can reach them: Landlock decides what is opened, not what chmod does. A
// program marked setuid would run with the node account's rights for every other account on the machine, and
// on a node that runs as root that is the whole machine. So in every mode with a sandbox, the calls that
// set a mode fail with "not permitted" when the mode has one of those two bits. Other modes pass. The
// private file tree (root_linux.go) is the layer that keeps read-only folders' files as they are; this one
// also holds where that tree cannot be built.
//
// A program built for another processor type than the ones listed is not looked at: ending it would break
// such programs in basic mode, which never had a filter. Strict mode's own filter ends them as before.

type modeCall struct {
	nr  uint32 // system call number
	arg int    // which argument is the mode, from 0
}

type modeArch struct {
	arch  uint32
	x32   bool // amd64: calls with the x32 bit set are refused, they would slip past the numbers
	calls []modeCall
}

const specialModeBits = 0o6000 // S_ISUID | S_ISGID

func modeBitsProgram(archs []modeArch) []sockFilter {
	const (
		ldAbs  = 0x20 // BPF_LD|BPF_W|BPF_ABS
		jeq    = 0x15 // BPF_JMP|BPF_JEQ|BPF_K
		jset   = 0x45 // BPF_JMP|BPF_JSET|BPF_K
		ret    = 0x06
		allow  = 0x7fff0000
		eperm  = 0x00050000 | 1
		x32Bit = 0x40000000
	)
	var blocks [][]sockFilter
	for _, a := range archs {
		b := []sockFilter{{ldAbs, 0, 0, 0}} // syscall number
		if a.x32 {
			b = append(b, sockFilter{jset, 0, 1, x32Bit}, sockFilter{ret, 0, 0, eperm})
		}
		for _, c := range a.calls {
			b = append(b,
				sockFilter{jeq, 0, 4, c.nr},
				sockFilter{ldAbs, 0, 0, uint32(16 + 8*c.arg)}, // the low half of the argument: these processors are little-endian
				sockFilter{jset, 0, 1, specialModeBits},
				sockFilter{ret, 0, 0, eperm},
				sockFilter{ret, 0, 0, allow})
		}
		blocks = append(blocks, append(b, sockFilter{ret, 0, 0, allow}))
	}
	prog := []sockFilter{{ldAbs, 0, 0, 4}} // architecture
	before := 0                            // instructions of the blocks before this one
	for i, a := range archs {
		prog = append(prog, sockFilter{jeq, uint8(len(archs) - i + before), 0, a.arch})
		before += len(blocks[i])
	}
	prog = append(prog, sockFilter{ret, 0, 0, allow})
	for _, b := range blocks {
		prog = append(prog, b...)
	}
	return prog
}

// applyModeBits installs the filter on this thread. Without a table for this processor there is none.
func applyModeBits() error {
	if len(modeBitsArchs) == 0 {
		return nil
	}
	return installFilter(modeBitsProgram(modeBitsArchs))
}
