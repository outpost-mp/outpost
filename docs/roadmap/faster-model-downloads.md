---
title: Model downloads over several connections
status: Built; tried against the real Hugging Face from a build machine, untested on the real cluster and with a real network folder
size: M
manual: Needs a fast internet line; unit tests cover pausing, broken connections, replaced files, full disks and slow flushes (cmd/outpost/download_ranges_test.go)
---
All downloads from Hugging Face used to share one HTTP/2 connection (Go does that by itself), so several at once were no faster than one. Each download now has connections of its own (`ownConnections`), and a file over 16 MB is fetched in pieces of 8 MB, up to 16 at a time (`download_ranges.go`). The pieces wait in memory and are written to the `.part` file strictly in order, so pausing, going on after a restart, the note of what is surely on disk and the checksum work as before. All downloads together hold at most a thirty-second of the memory and never over 256 MB; a slow line or a server that refuses gets fewer connections. A file whose server names no version (ETag or date), or does not send the parts it was asked for, comes over one connection. The 20-second flush now runs beside the writing instead of holding it up, and the checksum is worked out while the data is written.

Measured from a cloud build machine (16-thread limit does not apply; 639 MB file, checksums right): one download 26 to 73 MB/s before, 160 to 207 after; three at once 28 before, 414 to 436 after, using about 1.1 processor cores, with the program's answers to other requests as quick as when idle. Untested: the write speed of a real network folder at this rate, Windows and macOS.
