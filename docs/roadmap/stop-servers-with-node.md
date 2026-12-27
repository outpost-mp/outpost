---
title: A stopped node takes its model servers with it
status: Built; untested on real Windows, real Macs and the real cluster
size: S
manual: Unit tests start a real process with real child programs and signal it (node_end_unix_test.go). On a Mac, restart the node's service with launchctl while a picture model is loaded and see that no sd-server is left; on Windows, close the console window of a node started by hand and see that no llama-server.exe is left
---
A node that got a stop signal ended at once and left its server programs running, with their memory and the graphics
card's. Seen on Linux on the rig with `llama-server` after a TERM, INT or HUP sent to the node alone.

Which cases were real:

- **By hand, `kill`:** every server program stayed.
- **By hand, Ctrl+C or a closed terminal:** the signal goes to the whole process group. `llama-server` and the small
  servers are in it and ended; the picture server and vLLM have a group of their own and stay (from the code, not tried
  with the real programs).
- **systemd:** not affected, it ends everything in the service.
- **macOS service:** launchd ends the node's own process group, so the picture server would stay (from launchd's
  documentation, not tried).
- **Windows service:** not affected, its job object ends everything.
- **The built-in node:** the controller kills it after 15 seconds, and a model server that was slow to stop stayed.

Now:

- **One way to end** (`Node.end`, `cmd/outpost/node_end.go`) for Quit in the tray, a stop signal and the built-in node:
  running jobs are cancelled and can go to another node, the servers are stopped, the work folder is cleared. What still
  runs when the time is up is killed (60 seconds; 15 on a Mac, where launchd waits 20; 12 for the built-in node; 4 after a signal on
  Windows, which allows 5). A second signal kills at once.
- **Every server program is known** (`childSet`) until it has ended, also one that its manager has let go of and is still
  stopping.
- The process then ends by the signal itself, so systemd, launchd and the shell see what they saw before. A signal that
  was ignored when the node started (`nohup`) stays ignored.
- **Updates, restarts and rollbacks** work as before. A stop signal that arrives during one is no longer lost: the node is
  not started again.
- A model server that ends together with the node is not counted as a crash.

Left: a node that is killed outright (`kill -9`, out of memory) or crashes, outside a systemd or Windows service, still leaves its servers. Closed by
[crashed-node-leftovers](crashed-node-leftovers.md).
