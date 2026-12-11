package main

import "os"

// fileOwner reports nothing on Windows: a new file inherits the data folder's access list.
func fileOwner(os.FileInfo) (uid, gid int, ok bool) { return 0, 0, false }
