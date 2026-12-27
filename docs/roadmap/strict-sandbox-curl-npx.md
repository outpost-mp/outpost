---
title: Network for curl -s, npx --yes, wget -q, apt -y, mvn -q, ./mvnw and ./gradlew in the strict sandbox
status: Built (#1078, and this PR for wget, apt and ./mvnw), the owner's choices of 2026-12-27; untested on the real cluster
size: S
manual: Unit test TestNeedsNetwork. By hand, set a node's sandbox to strict and run a task whose test command is `curl -sI https://example.com`. It gets an answer
---
In the strict sandbox a command has no network unless it looks like it downloads something. An option after the name hid that for
`curl`, `npx`, `wget`, `apt` and `mvn`, and the Gradle and Maven wrappers were not known, so the download failed with "could not resolve host". These now
get the network whatever follows the name. Nothing else about the sandbox changes: the rules for files and the deny list for system
calls stay as they are.
