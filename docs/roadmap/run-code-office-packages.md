---
title: Run code gets the Excel and Word packages (openpyxl, python-docx)
status: Built (this PR); a real fetch and import passed on the build machine, the cluster is untested
size: M
release: 1.5
checks: live.edit-xlsx, live.edit-docx, live.make-xlsx, live.make-docx
---
The owner's decision (2026-12-17, "Yes, install them on demand"). In live lab runs 9 to 16 the most repeated cause of a failed or damaged Office file was the same: the model imported `openpyxl`, the node did not have it, and the model then built the spreadsheet by hand from zip and XML (a cell type Excel does not know in run 12, no file at all in the first short run).

A node that allows commands, has Python and `uv`, and whose sandbox confines files (Linux with Landlock) now fetches `openpyxl` 3.1.5 and `python-docx` 1.2.0 (with et-xmlfile, lxml and typing_extensions) once, with `uv pip install --target`, into `toolchains/pylibs/site` in its data folder, and puts that folder on `PYTHONPATH` for jobs that start Python (`node_pylibs.go`). The toolchains folder is read-only inside the sandbox. The node reports the packages in its tool list as `pylibs`; the controller tells the model in the `run_code` description that they can be imported, sends Python runs to nodes that have them when some do, and installs `uv` in the background on a Python node without it (`controller_pylibs.go`). Nothing is added to the binary or to the system's Python. A mark file records the versions and the Python minor version, so a Python upgrade or a new pin fetches again; a failed fetch is tried again after 30 minutes at the earliest and leaves no half-filled folder. Local-only mode stops the fetch, and `OUTPOST_NO_PYLIBS=1` turns it off.

Only the node's own Python gets the folder (not a project's `.venv/bin/python` or a second Python version). Nodes where a job could write to the toolchains folder (sandbox off, Windows, macOS, old kernels) are left out, because `PYTHONPATH` comes before the standard library and one job could leave code for the next. The planner is not told about the packages, since a task's commands start through a shell and do not get them.

Judgement calls: only the versions are pinned, not file hashes, because lxml is a compiled package with one file per Python version and platform (as with the vLLM install); the fetch goes from the node to the Python package index, like a model from Hugging Face in direct storage, not through the controller; `--only-binary` so nothing is compiled on a node. Untested: the real cluster, a node whose Python is older than 3.9 (the fetch fails and jobs run as before).
