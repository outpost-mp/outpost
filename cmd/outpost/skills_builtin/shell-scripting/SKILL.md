---
name: shell-scripting
description: Use when asked to write, explain or fix a shell script or command: bash or sh on Linux and macOS, PowerShell on Windows, or a Python script for automating files, backups, logs or system tasks.
---

# Shell and scripting

## Steps

1. **Know the target:** operating system and shell (Linux bash, macOS zsh or bash 3.2 (no bash 4 features such as associative arrays or `mapfile`), Windows
   PowerShell 5.1 or PowerShell 7). If unknown, ask once, or write for Linux bash and say so.
2. **Give the script** in one code block marked with its language, then how to run it (one line).
3. **Explain** only the parts that are not obvious, in a short list after the code.

## Write it safely

- bash: start with `#!/usr/bin/env bash` and `set -euo pipefail`; quote every variable (`"$file"`); use
  `"$@"`; use `mktemp` for temporary files and remove them with `trap`.
- PowerShell: `$ErrorActionPreference = 'Stop'`; full cmdlet names (`Get-ChildItem`, not `gci`) in
  scripts; test anything that deletes or moves with `-WhatIf` first.
- Python: the standard library first (`pathlib`, `shutil`, `subprocess` with a list of arguments, never
  `shell=True` with user input).
- Anything that deletes, overwrites or changes the system: add a dry-run mode or print what it would do
  first, and say so in the answer. Never `rm -rf` a path built from a variable that might be empty.
- No secrets in the script: read them from environment variables or a file the person names.
- Do not run `curl … | sh` from unknown sources, and never suggest `chmod 777`.
- Use placeholders for hosts and users (`192.0.2.10`, `admin`) unless the person gave real ones.

## Test it

If **Run code** is on and the script is safe to run in an empty folder, run it there (sh or Python) on
sample files you create, and show the output. Say that it was not run on the person's own machine. PowerShell cannot be run here.
