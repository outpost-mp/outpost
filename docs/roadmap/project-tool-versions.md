---
title: Projects get the tools and versions they ask for
status: Built (this PR); untested on the real cluster
size: M
manual: Unit tests cover the choice of node and the installs with stubs; the repository's own checks were run in the node's sandbox by hand
---
A command that runs a script of the project (such as `sh scripts/check` or `make test`) used to go to any node, because only its first word counted. The tools inside the script are now looked for too. A version asked for in `go.mod`, `.nvmrc`, `.node-version`, `package.json`, `.python-version` or `pyproject.toml` picks a node that has it, and Go or Node.js is installed or updated on one node where none does (Node.js on Linux is now installed by itself, as uv and Go were). Before, a newer Go was downloaded into every task's cache, where `go build -overlay` refuses to change its files. A tool is swapped only when no command runs on the node. What cannot be provided is named in the task log. Code: `cmd/outpost/tool_needs.go`, `swapTool` in `cmd/outpost/toolchain.go`. Not covered: Rust, versions older than the node's.
