//go:build linux && amd64

package outpost

import _ "embed"

// Libgomp is GCC's OpenMP runtime (GPLv3 with the GCC Runtime Library Exception; see
// bundled/LICENSE-libgomp.txt), gzipped. llama.cpp's Linux builds need it and minimal
// Ubuntu/Debian installs lack it. Only the linux/amd64 binary carries it.
//
//go:embed bundled/linux-amd64/libgomp.so.1.gz
var Libgomp []byte

// Libatomic is GCC's library of atomic operations (same licence and source), gzipped. Node.js
// needs it since version 26 and minimal Debian and Ubuntu installs lack it.
//
//go:embed bundled/linux-amd64/libatomic.so.1.gz
var Libatomic []byte
