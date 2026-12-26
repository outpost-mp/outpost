package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// termColumns is the width of the console f is, or 0.
func termColumns(f *os.File) int {
	var info windows.ConsoleScreenBufferInfo
	if windows.GetConsoleScreenBufferInfo(windows.Handle(f.Fd()), &info) != nil {
		return 0
	}
	return int(info.Window.Right-info.Window.Left) + 1
}
