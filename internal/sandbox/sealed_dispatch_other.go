//go:build linux && !amd64 && !arm64

package sandbox

func runSealed(string) { panic(errSealed) }
