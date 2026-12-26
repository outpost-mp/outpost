package sandbox

const seccompArch = 0xC000003E // AUDIT_ARCH_X86_64

// ptrace, mount, umount2, pivot_root, swapon, swapoff, reboot, init_module, delete_module,
// finit_module, kexec_load, add_key, request_key, keyctl, setns, perf_event_open,
// process_vm_writev, bpf
var seccompDeny = []uint32{101, 165, 166, 155, 167, 168, 169, 175, 176, 313, 246, 248, 249, 250, 308, 298, 311, 321}

const sysSocket = 41 // socket(2)

// The calls that set a file's mode, with the place of the mode among their arguments: chmod, fchmod,
// fchmodat, fchmodat2; then the same for 32-bit programs, which this kernel also runs.
var modeBitsArchs = []modeArch{
	{arch: seccompArch, x32: true, calls: []modeCall{{90, 1}, {91, 1}, {268, 2}, {452, 2}}},
	{arch: 0x40000003, calls: []modeCall{{15, 1}, {94, 1}, {306, 2}, {452, 2}}}, // AUDIT_ARCH_I386
}
