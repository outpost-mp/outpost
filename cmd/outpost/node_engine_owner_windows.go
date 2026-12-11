package main

// chownLike does nothing on Windows: the file inherits the data folder's access list.
func chownLike(path, like string) {}
