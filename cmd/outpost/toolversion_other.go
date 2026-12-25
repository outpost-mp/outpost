//go:build !windows

package main

func programFileVersion(string) (string, bool) { return "", false } // see versionInFile
