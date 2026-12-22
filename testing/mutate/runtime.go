//go:build linux

package main

// rtSource is the small package compiled into the instrumented test programs (through go's -overlay,
// so it never exists in the tree). A mutant is live when OUTPOST_MUTANT holds its number. Programs the
// tests start with a cleaned environment (the exec sandbox, the PDF reader) look it up in their parents.
const rtSource = `package mutrt

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
	"syscall"
)

var active = -1
var hits []byte

func init() {
	if v := lookup("OUTPOST_MUTANT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			active = n
		}
	}
	if p := lookup("OUTPOST_MUTANT_HITS"); p != "" {
		f, err := os.OpenFile(p, os.O_RDWR, 0)
		if err != nil {
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return
		}
		if m, err := syscall.Mmap(int(f.Fd()), 0, int(st.Size()), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED); err == nil {
			hits = m
		}
	}
}

func lookup(name string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	pid := os.Getppid()
	for i := 0; i < 6 && pid > 1; i++ {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
		if err != nil {
			return ""
		}
		for _, kv := range bytes.Split(b, []byte{0}) {
			if v, ok := bytes.CutPrefix(kv, []byte(name+"=")); ok {
				return string(v)
			}
		}
		st, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return ""
		}
		rest := bytes.Fields(st[bytes.LastIndexByte(st, ')')+1:])
		if len(rest) < 2 {
			return ""
		}
		pid, _ = strconv.Atoi(string(rest[1]))
	}
	return ""
}

func M(id int) bool {
	if hits != nil {
		hits[id] = 1
	}
	return id == active
}

type Num interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr | ~float32 | ~float64
}
`

// rtShim is added to every instrumented package. %s is the import path of the package above.
const rtShim = `package %s

import "%s"

func mutM(id int) bool { return mutrt.M(id) }

func mutErr(id int, err error) error {
	if err != nil && mutrt.M(id) {
		return nil
	}
	return err
}

func mutAdd[T mutrt.Num](id int, a, b T) T {
	if mutrt.M(id) {
		return a - b
	}
	return a + b
}

func mutSub[T mutrt.Num](id int, a, b T) T {
	if mutrt.M(id) {
		return a + b
	}
	return a - b
}

func mutMul[T mutrt.Num](id int, a, b T) T {
	if mutrt.M(id) {
		return a / b
	}
	return a * b
}

func mutDiv[T mutrt.Num](id int, a, b T) T {
	if mutrt.M(id) {
		return a * b
	}
	return a / b
}

var _ = []any{mutM, mutErr, mutAdd[int], mutSub[int], mutMul[int], mutDiv[int]}
`
