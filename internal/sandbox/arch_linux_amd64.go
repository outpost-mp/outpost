package sandbox

const seccompArch = 0xC000003E // AUDIT_ARCH_X86_64

// ptrace, mount, umount2, pivot_root, swapon, swapoff, reboot, init_module, delete_module,
// finit_module, kexec_load, add_key, request_key, keyctl, setns, perf_event_open,
// process_vm_writev, bpf
var seccompDeny = []uint32{101, 165, 166, 155, 167, 168, 169, 175, 176, 313, 246, 248, 249, 250, 308, 298, 311, 321}

// socket, sendto, sendmsg, sendmmsg
const sysSocket, sysSendto, sysSendmsg, sysSendmmsg = 41, 44, 46, 307

// 32-bit programs (AUDIT_ARCH_I386) and their calls that make a socket of any kind: socketcall, socket, io_uring_setup.
const compatArch = 0x40000003

var compatSocketCalls = []uint32{102, 345, 359, 369, 370, 425}

var modeBitsArchs = modeBitsAMD64
