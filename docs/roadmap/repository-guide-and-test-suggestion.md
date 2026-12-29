---
title: A guide for your own repository, and a suggested test command
status: Built (this PR); untested on real repositories and servers
size: S
release: 1.6
e2e: gitwalk.py
---
[Work on your own repository](../own-repository.md) takes a person from making the token to a merged pull request, with what to do when something fails. In a project's settings an empty test command now has a line under it saying what the files suggest (Go, Cargo, npm, unittest, pytest, a Makefile `test` target), with **Use it** to fill in the test and setup commands; nothing is saved or run by itself (`suggestCommands`, `GET /api/projects/{id}/suggested-commands`, `pjSuggestCommands`).
