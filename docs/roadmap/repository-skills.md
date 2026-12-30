---
title: A repository's own skills in its project
status: Built; untested with real models and on the real cluster
size: M
e2e: reposkills.py
---
Skills in a project's files (`.claude/skills/<name>/SKILL.md`, as Claude Code uses them) can be followed by the project's chat and tasks after the owner approves each one in Project settings → Skills. The approval is for the exact content of every file of the skill: a change stops it and asks again, with a diff. Only the owner, signed in to the web UI, can approve; an API token never counts. A task goes by the skill in its own files, so one changed on a branch waits too. Approvals are in the project's folder (`skills.json`, and the approved text in `skills-approved/` for the diff). Not built: `.claude/commands` and `.claude/agents`, and `allowed-tools`.
