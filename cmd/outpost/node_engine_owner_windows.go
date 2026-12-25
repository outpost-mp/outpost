package main

import "os"

// fileOwner reports nothing on Windows: a new file inherits the data folder's access list.
func fileOwner(os.FileInfo) (uid, gid int, ok bool) { return 0, 0, false }

// asNodeAccount is for systems where the command runs as root and the node as another account.
func asNodeAccount(string) error { return nil }

func ownLikeFolder(string, ...string) {}

func ownedBy(os.FileInfo, int) bool { return true } // only the Linux installer asks
