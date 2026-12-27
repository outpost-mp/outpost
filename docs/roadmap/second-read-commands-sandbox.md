---
title: Second read of the code that runs commands
status: Built (this PR); untested on the real cluster, real Windows and macOS
size: M
manual: Unit tests replay every fault on Linux (`exec_second_read_test.go`, `toolchain_test.go`, `internal/sandbox`, `internal/toolscript`). By hand on Windows, let a chat's Python program print a check mark
---
The sandbox, tool scripts, tools on a node and what tests and Run code get back were read a second time on 2026-12-27.

**Fixed**

- **Run code lost files between 1 and 8 MB**: a photo or a workbook a program made was called too big to return. The controller fetches them from the node's port 8444, for a minute at most, and says so when that port is closed.
- **Output of a command that ran out of time was thrown away**, so a model could not see which test hangs.
- **Java, Maven and Gradle** failed in the sandbox: they looked for their folders in the account's home folder and `/tmp`.
- **`tar`** ended with an error on a node that runs as root, although it had unpacked everything.
- **A crash or a lack of memory** was only "exit code -1". The output names it now.
- **A busy node lost its tools for an hour** when Python or another program did not say its version within 4 seconds.
- Sound Office files written by Python's ElementTree or .NET were called broken.
- The browse tool says what an app printed that does not answer.
- With the sandbox off, a previewed app that starts other programs kept running and held its port.
- Tool scripts: `f"{'1234.50':.2f}"` gave 12, `{:,}` gave 1.2e+06 for fractions, `isinstance(result, list)` was False.
- Windows: Python ended with an error when it printed a check mark or an emoji. It runs with `PYTHONUTF8=1` now.

**Found and left**

- The strict sandbox opens the network for `wget https://…` and `apt install`, but not when an option follows the name (`wget -q`,
  `apt -y`), nor for `./mvnw`. The same for `curl -s`, `npx --yes`, `mvn -q` and `./gradlew` is fixed, see
  [strict-sandbox-curl-npx](strict-sandbox-curl-npx.md).
- `/tmp` itself stays read-only in the sandbox. A program that ignores `TMPDIR` (.NET) fails there.
- macOS: a node started by the system does not find Homebrew's or Go's own folder. Whether a root service should run programs
  from folders a user owns is the owner's choice.
- `go run` in Run code builds the standard library each time, within the 60-second limit.
- A node that failed its first test of the sealed space for connector programs at a busy start kept them off until the switch
  was used or the node restarted. Built since: [connector-check-again.md](connector-check-again.md).
