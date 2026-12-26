package sandbox

const seccompArch = 0xC00000B7 // AUDIT_ARCH_AARCH64

// same list as amd64, arm64 numbers
var seccompDeny = []uint32{117, 40, 39, 41, 224, 225, 142, 105, 106, 273, 104, 217, 218, 219, 268, 241, 271, 280}

const sysSocket = 198 // socket(2)

// The calls that set a file's mode, with the place of the mode among their arguments: fchmod, fchmodat,
// fchmodat2; then chmod and those for 32-bit programs, where the processor runs them.
var modeBitsArchs = []modeArch{
	{arch: seccompArch, calls: []modeCall{{52, 1}, {53, 2}, {452, 2}}},
	{arch: 0x40000028, calls: []modeCall{{15, 1}, {94, 1}, {333, 2}, {452, 2}}}, // AUDIT_ARCH_ARM
}
