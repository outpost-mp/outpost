package sandbox

const seccompArch = 0xC00000B7 // AUDIT_ARCH_AARCH64

// same list as amd64, arm64 numbers
var seccompDeny = []uint32{117, 40, 39, 41, 224, 225, 142, 105, 106, 273, 104, 217, 218, 219, 268, 241, 271, 280}

// socket, sendto, sendmsg, sendmmsg
const sysSocket, sysSendto, sysSendmsg, sysSendmmsg = 198, 206, 211, 269

// 32-bit programs (AUDIT_ARCH_ARM) and their calls that make a socket of any kind: socket, io_uring_setup.
const compatArch = 0x40000028

var compatSocketCalls = []uint32{281, 290, 296, 374, 425}

var modeBitsArchs = modeBitsARM64
