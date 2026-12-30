---
title: Fix rounds write their fix and hand on what they found
status: Built (this PR); untested on the real cluster
size: S
release: 1.0
manual: Needs a real local model that loops or runs out of time; fix_without_change_test.go covers the rules with a stand-in
---
On the real cluster a node's model found a bug in a fix round and changed no file: two rounds ran to the time limit
testing, the third was stopped for repeating a command that had been refused as outside the project, and fixing
ended. Now a fixer is told half way to write its fix, a stopped one with nothing written gets a last turn of at most
three answers in which it can only read and write (`agent.go`), and a node's round that was stopped goes on to the
next round. A round's closing words go to the later rounds and, while the tests fail, to a follow-up's planner. A
refused command no longer counts as a repeated one. Regular expressions and comments in `node -e` code are not read
as paths (`maskRegexes` in `tasks_scope.go`).
