//go:build linux && arm64

package outpost

import _ "embed"

// Libatomic: see embed_linux_amd64.go.
//
//go:embed bundled/linux-arm64/libatomic.so.1.gz
var Libatomic []byte
