---
title: Whole-node read, jobs, sandbox, tools and package cache
status: Built (this PR); untested on the real cluster, real Windows and macOS
size: M
manual: Unit tests replay every fault on Linux (`node_workfiles_test.go`, `node_pkgcache_test.go`, `toolchain_test.go`, `internal/sandbox`). By hand on Windows, install Chromium on a node and see that no browser window opens by itself
---
All node code was read line by line on 2026-12-25 by nine readers. This is the part about running commands.

**Fixed**

- **A result with very many small files** (about 22,000) was larger than the controller accepts. The controller closed the
  connection and the node sent the same result again, once a second. Such files are fetched one by one now, or the job
  says there are too many. No report over the limit is sent any more.
- **Job files could stay on a node for good** when a command left a read-only folder and the node does not run as root.
  They are deleted, and a folder that cannot be deleted is tried again.
- **Long commands** (over 30 to 100 KB, such as one that writes an HTML file) failed in the sandbox with "argument list
  too long". The sandbox's rules travel in a sealed memory file, and a command without whole rules does not run.
- **The build cache of a running job** could be deleted by the clean-up after a node's restart.
- **`go get module@latest`** chose an old version once an earlier task had used the module on that node.
- **A changed tool was never reported** by the hourly look.
- Java versions other than 17 and 21, PHP's modules and parts of R and Maven did not work in the sandbox.
- The browse tool waited for ever on `alert()`, and saw nothing inside `display: contents`.
- With the sandbox off (always on macOS) a stopped command could leave programs running.
- Windows: the look for a browser started Chrome or Edge, and Chromium could not be installed.
- Windows PowerShell: a program that wrote to its error output with `2>&1` counted as failed.
- A failed collect kept its big files for 30 minutes; nothing was collected from a data folder with `[ ]` in its path; free
  space was read wrongly on some shared folders; Outpost's own Node.js was refused in a linked data folder.

**Found and left**

- PHP's command-line settings are readable in the sandbox, and an owner can have put a password there. Without them PHP
  has no modules. The settings for web servers stay hidden.
- Without the network, `@latest` still gives the newest version the node has.
- Whether a page in the browse tool can reach a private address through a WebSocket or a new tab was not settled: the
  build machine's own network rules hid the answer.
