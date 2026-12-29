---
title: Commands get a short temporary folder
status: Built (this PR); tested in the sandbox on Linux, untested on the real cluster
size: S
manual: The sandbox tests in internal/sandbox/shorttmp_linux_test.go cover it with and without a private file tree
---
A sandboxed command's temporary folder is inside its job folder, whose path is long, so every program that puts a unix socket there failed with "bind: invalid argument" (107 characters at most): test suites, database servers, language servers. The folder now has a short name as well. Where the node can build a private file tree it is mounted at `/tmp`, so programs that write to `/tmp` without asking `TMPDIR` work too; elsewhere a link in the machine's `/tmp` leads to it and is removed when the command ends (not where the node's owner opened `/tmp` to commands). The files stay in the job folder and are deleted with it, and what a command may open is unchanged. Code: `internal/sandbox/shorttmp_linux.go`. As on most machines, moving a file from `/tmp` to the project is then a copy between two mounts: a program that only renames, with no fallback, gets "cross-device link".
