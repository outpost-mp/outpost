---
title: Project chats read the project's Artifacts
status: Built (this PR); untested on the real cluster
size: S
release: 1.5
checks: live.project-files
---
A project chat's read-only tools (list_files, read_file, search, outline) only reach the project's code folder, so a file uploaded to the project's Artifacts was invisible to it (live lab run, 2026-12-12: "What does the pro plan cost according to prices.csv in the Artifacts?" listed and read code only). Project chats and project conversations now also get `list_artifacts` and `read_artifact` when the Artifacts folder holds a file (`projects_chat_artifacts.go`): documents are read as their extracted text, links that lead out are refused, and each call is a chip. Like the code files, what is read goes to the project chat's model, which can be a cloud planner if the project uses one (judgement call). Models without tool calling do not see the Artifacts.
