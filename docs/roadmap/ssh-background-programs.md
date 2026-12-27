---
title: SSH commands that leave a program running finish at once
status: Built (this PR); tried against OpenSSH 9.6, untested on the real cluster
size: S
release: 1.0
manual: Unit tests with a small SSH server that behaves as OpenSSH does (ssh_background_test.go); background programs, exit codes and time limits were also tried by hand against OpenSSH 9.6 on Linux. No lab check starts a background program.
---
A command over SSH that started a program and left it running (`myserver &`) was held until its time limit and then reported as stopped, although it had worked. The cause: Go's `ssh.Session` gives the exit code only when all output is closed, and the program left behind holds it open. `sshRun` (`cmd/outpost/ssh_servers.go`) now reads the exit code itself. After it, output still on its way is read until it has been quiet for 2 seconds, 10 seconds at most; if it is still open then, the result has `background: true`, and the chat and `outpost ssh` say that something runs on and how to start it so that it keeps running. The program is not ended. A command that itself runs too long is stopped and reported as before, and one that had finished when the chat was stopped is logged with its exit code, not as stopped.

**Left:** OpenSSH refuses to end a command for a login as `root`, so there a command stopped at its time limit may run on although the answer says it was stopped (the guide says so). A command whose request ends in the moment between sending it and the server's answer is logged as not run, although it may have started (as before).
