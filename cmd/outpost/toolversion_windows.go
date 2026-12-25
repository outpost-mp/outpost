package main

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// programFileVersion reads the version a program's file says it has, without starting it. False: the file cannot be
// read as a program, or says none.
func programFileVersion(path string) (string, bool) {
	size, err := windows.GetFileVersionInfoSize(path, nil)
	if err != nil || size == 0 {
		return "", false
	}
	buf := make([]byte, size)
	if err := windows.GetFileVersionInfo(path, 0, size, unsafe.Pointer(&buf[0])); err != nil {
		return "", false
	}
	var info *windows.VS_FIXEDFILEINFO // points into buf
	var n uint32
	if err := windows.VerQueryValue(unsafe.Pointer(&buf[0]), `\`, unsafe.Pointer(&info), &n); err != nil || info == nil || n < uint32(unsafe.Sizeof(*info)) {
		return "", false
	}
	v := fmt.Sprintf("%d.%d.%d.%d", info.FileVersionMS>>16, info.FileVersionMS&0xffff, info.FileVersionLS>>16, info.FileVersionLS&0xffff)
	return v, v != "0.0.0.0"
}
