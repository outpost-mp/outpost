---
title: A Claude model per project
status: Built (this PR); untested on the real cluster and with the real Claude API
size: S
manual: Covered by the Go test TestProjectClaudeModel; no browser or lab script chooses a project's model yet
---
A project has its own Claude model beside its own planner (project settings, owner only): tasks, saved tasks and the
project chat use it whenever Claude plans or answers. Empty follows the model in Settings, and so does a model that
is no longer offered. A model picked for one task or message wins. Code: `Settings.claudeFor` in
`claude_settings.go`, `projects.go`, `web/planner.js` (`claudeDefault`).
