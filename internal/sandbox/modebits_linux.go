//go:build linux

package sandbox

// No setuid or setgid bits. A sandboxed command runs as the node's account and may change the mode of that
// account's files wherever it can reach them: Landlock decides what is opened, not what chmod does. So in
// every mode with a sandbox, the calls that set a mode on a file or folder, or make a file with one, fail
// with "not permitted" when the mode has one of those two bits. Other modes pass. The two calls that
// take a mode through memory, where a filter cannot read it (openat2, io_uring), answer "not there", as on
// an older kernel; programs fall back to the plain calls. The private file tree (root_linux.go) is the
// layer that keeps read-only folders' files as they are; this one also holds where that tree cannot be built.
//
// A program built for another processor type than the ones listed is not looked at: ending it would break
// such programs in basic mode, which never had a filter. Strict mode's own filter ends them as before.

type modeCall struct {
	nr    uint32 // system call number
	mode  int    // which argument is the mode, from 0; -1: the whole call answers "not there"
	flags int    // which argument holds the open flags, when the mode only counts with O_CREAT or O_TMPFILE; -1: none
}

func setsMode(nr uint32, arg int) modeCall         { return modeCall{nr, arg, -1} }
func createsWith(nr uint32, flags, m int) modeCall { return modeCall{nr, m, flags} }
func notThere(nr uint32) modeCall                  { return modeCall{nr, -1, -1} }

type modeArch struct {
	arch  uint32
	x32   bool // amd64: calls with the x32 bit set are refused, they would slip past the numbers
	calls []modeCall
}

const (
	specialModeBits = 0o6000   // S_ISUID | S_ISGID
	createFlags     = 0x400040 // O_CREAT | __O_TMPFILE, the same on these processors
)

// chmod, fchmod, fchmodat, fchmodat2; open, openat, creat, mknod, mknodat; openat2, io_uring_setup.
// Then the same for the 32-bit programs these kernels also run.
var modeBitsAMD64 = []modeArch{
	{arch: 0xC000003E, x32: true, calls: []modeCall{setsMode(90, 1), setsMode(91, 1), setsMode(268, 2), setsMode(452, 2),
		createsWith(2, 1, 2), createsWith(257, 2, 3), setsMode(85, 1), setsMode(133, 1), setsMode(259, 2), notThere(437), notThere(425)}},
	{arch: 0x40000003, calls: []modeCall{setsMode(15, 1), setsMode(94, 1), setsMode(306, 2), setsMode(452, 2), // AUDIT_ARCH_I386
		createsWith(5, 1, 2), createsWith(295, 2, 3), setsMode(8, 1), setsMode(14, 1), setsMode(297, 2), notThere(437), notThere(425)}},
}

// arm64 has no chmod, open, creat or mknod of its own.
var modeBitsARM64 = []modeArch{
	{arch: 0xC00000B7, calls: []modeCall{setsMode(52, 1), setsMode(53, 2), setsMode(452, 2),
		createsWith(56, 2, 3), setsMode(33, 2), notThere(437), notThere(425)}},
	{arch: 0x40000028, calls: []modeCall{setsMode(15, 1), setsMode(94, 1), setsMode(333, 2), setsMode(452, 2), // AUDIT_ARCH_ARM
		createsWith(5, 1, 2), createsWith(322, 2, 3), setsMode(8, 1), setsMode(14, 1), setsMode(324, 2), notThere(437), notThere(425)}},
}

const (
	bpfLdAbs  = 0x20 // BPF_LD|BPF_W|BPF_ABS
	bpfJeq    = 0x15 // BPF_JMP|BPF_JEQ|BPF_K
	bpfJset   = 0x45 // BPF_JMP|BPF_JSET|BPF_K
	bpfRet    = 0x06
	retAllow  = 0x7fff0000
	retEPERM  = 0x00050000 | 1
	retENOSYS = 0x00050000 | 38
)

func modeBitsProgram(archs []modeArch) []sockFilter {
	const x32Bit = 0x40000000
	arg := func(n int) uint32 { return uint32(16 + 8*n) } // the low half of the argument: these processors are little-endian
	var blocks [][]sockFilter
	for _, a := range archs {
		b := []sockFilter{{bpfLdAbs, 0, 0, 0}} // syscall number
		if a.x32 {
			b = append(b, sockFilter{bpfJset, 0, 1, x32Bit}, sockFilter{bpfRet, 0, 0, retEPERM})
		}
		for _, c := range a.calls {
			switch {
			case c.mode < 0:
				b = append(b, sockFilter{bpfJeq, 0, 1, c.nr}, sockFilter{bpfRet, 0, 0, retENOSYS})
			case c.flags < 0:
				b = append(b,
					sockFilter{bpfJeq, 0, 4, c.nr},
					sockFilter{bpfLdAbs, 0, 0, arg(c.mode)},
					sockFilter{bpfJset, 0, 1, specialModeBits},
					sockFilter{bpfRet, 0, 0, retEPERM},
					sockFilter{bpfRet, 0, 0, retAllow})
			default:
				b = append(b,
					sockFilter{bpfJeq, 0, 7, c.nr},
					sockFilter{bpfLdAbs, 0, 0, arg(c.flags)},
					sockFilter{bpfJset, 1, 0, createFlags}, // without them the mode argument is not read, and may hold anything
					sockFilter{bpfRet, 0, 0, retAllow},
					sockFilter{bpfLdAbs, 0, 0, arg(c.mode)},
					sockFilter{bpfJset, 0, 1, specialModeBits},
					sockFilter{bpfRet, 0, 0, retEPERM},
					sockFilter{bpfRet, 0, 0, retAllow})
			}
		}
		blocks = append(blocks, append(b, sockFilter{bpfRet, 0, 0, retAllow}))
	}
	prog := []sockFilter{{bpfLdAbs, 0, 0, 4}} // architecture
	before := 0                               // instructions of the blocks before this one
	for i, a := range archs {
		prog = append(prog, sockFilter{bpfJeq, uint8(len(archs) - i + before), 0, a.arch})
		before += len(blocks[i])
	}
	prog = append(prog, sockFilter{bpfRet, 0, 0, retAllow})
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
