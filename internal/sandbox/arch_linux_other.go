//go:build linux && !amd64 && !arm64

package sandbox

const seccompArch = 0

var seccompDeny []uint32

const sysSocket, sysSendto, sysSendmsg, sysSendmmsg = 0, 0, 0, 0

const compatArch = 0

var compatSocketCalls []uint32

var modeBitsArchs []modeArch
