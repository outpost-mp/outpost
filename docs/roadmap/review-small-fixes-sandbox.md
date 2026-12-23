---
title: Small review findings in the sandbox and running commands
status: Built (this PR); untested on real Windows and real Macs
size: S
manual: Covered by Go tests only (review_lows_sandbox_test.go, internal/sandbox/linux_test.go)
---
The Low findings of the December 2026 line-by-line review for the sandbox and for running commands on nodes (SB-11 to SB-16, SB-18 to SB-22; SB-17 was not real, Go already handles it).

- **Sandbox:** the short list of refused system calls also covers their second (x32) numbering, as the network lock already did.
- **Files:** a link to something that does not exist yet counts as outside the working folder, and an unpacked llama.cpp archive cannot reach outside its folder through a link of its own.
- **Go and tool installs:** older Go archives for the same platform are deleted again (the check never matched), and a node installs one tool at a time.
- **Jobs without the sandbox:** Go and general caches go into the task's own cache, as with the sandbox, and are deleted with it.
- **Screenshots:** an app that never answers gives an error with the end of its log. It used to give two pictures of the browser's error page. The app's child processes are ended with it.
- **Page reader:** a long page is cut so that its answer always arrives whole, never in the middle of a character.
- **Smaller:** a file of up to the size limit can be saved in the project editor however its text is encoded, and a Word file with a page background drawing is no longer called damaged.
