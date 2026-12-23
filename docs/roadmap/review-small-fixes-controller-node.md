---
title: Small review findings in the controller and node core
status: Built (this PR); untested on the real cluster
size: S
manual: Covered by Go tests only (review_lows_core_test.go, transfer/blame_test.go)
---
The Low findings of the December 2026 line-by-line review for the controller and node core that were still real (CC-5 to CC-8, CC-10 to CC-12, NC-11 to NC-13).

- **Settings:** a request that is refused leaves every setting as it was. A token that cannot be encrypted answers with an error instead of clearing the saved one.
- **State stream:** a person who comes back gets the state of now first, never one from their last visit (or from before their role changed). A tab that opens in the moment the stream stops still gets updates. Open tabs no longer hold a controller stop for 10 seconds.
- **Disk:** the state view reads the disk before it takes the controller's main lock, so a slow data disk does not hold up everything else.
- **Joining:** a node gets its key only once the controller has it on disk. If the disk is full the node is told so, and the same join code can be used again.
- **Removing a node** drops all of its records, and nothing it still sends brings them back.
- **What a node reports is checked further:** an ended job is ended whatever status it names, only the nodes a copy came from can be marked bad, only real models count as used, and a node that keeps failing an update notifies at most once every 10 minutes (its History lists every failure).
- **Collected files:** small files are sent inside the message up to 22 MiB together (the controller's limit for a message is 32 MiB); the rest are fetched like big files.
- **Copies between nodes:** a source that sends nothing for a minute is given up and its part fetched elsewhere. A source that publishes wrong part hashes no longer gets the honest ones skipped for an hour.
- A freeze is notified once, not again at every restart in the next minutes. Diagnostics keeps the logs of two nodes with the same name apart.
