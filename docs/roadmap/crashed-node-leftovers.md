---
title: A crashed node's model servers are ended
status: Built; untested on real Windows, real Macs and the real cluster
size: S
manual: Unit tests kill a real process that has real child programs (node_leftovers_unix_test.go; node_leftovers_windows_test.go has to be run on Windows). On a Mac, load a model on a node started by hand, kill -9 the node, start it again and see one llama-server; on Windows, end outpost.exe in Task Manager for a node that is not a service and see that llama-server.exe goes with it
---
The gap that [stop-servers-with-node](stop-servers-with-node.md) left: a node that crashed or was killed outright (`kill -9`, out of
memory) outside a systemd or Windows service left its server programs running, with their memory and the graphics card's. Seen on Linux on the
rig: after `kill -9` and a new start, the old `llama-server` ran beside the new one, and nothing would ever have ended it. A
starting node did nothing about leftovers.

This covers every server program a node starts (`startChild`): llama-server for the chat model and for pools, the small model
servers, the picture server, the memory-lending server and vLLM.

- **Linux and macOS** (`node_leftovers_unix.go`): the node keeps a note of each server while it runs, an empty file in `servers` in
  its data folder. The next node with that folder, once it holds the folder's lock and before it starts anything, ends what is
  still there and waits up to 10 seconds until its memory is free.
- **Windows** (`node_leftovers_windows.go`): the servers are in a job object that only the node holds, so Windows ends them
  at once when the node is gone.

**What it never ends:** anything this data folder's node did not start. A note holds the program's number and when it
started (on Linux to the clock tick and with the id of that start of the machine, on a Mac to the microsecond), and both
must be right (`platform.ProcessBirth`). A person's own `llama-server`, another node on the machine and a program that got
the number later never match. Looking for programs by name or path was not done for that reason.

Left:

- On Linux and macOS the servers of a crashed node stay until the node is started again. systemd ends them by itself, and launchd starts
  the node again by itself.
- A node killed in the moment between the start of a server and its note (well under a millisecond) leaves that server.
- vLLM's workers are ended with vLLM. If vLLM itself was killed separately before the node came back, workers that
  outlived it are left alone, because nothing proves any more whose they are.
- Servers that a node from before this version left are not known.
