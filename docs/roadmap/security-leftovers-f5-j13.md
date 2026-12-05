---
title: Security leftovers F-5 and J-13
status: Built (this PR); untested on the real cluster
size: S
manual: A node check and a source-structure Go test; nothing to run on the cluster beyond the existing exec checks.
---
F-5: the stable-diffusion picture server has no API key (a key flag may exist only in unreleased builds, and a flag would show in the command line anyway), so a node that is running it (`Heartbeat.ImageServer`) takes no commands unless its sandbox is strict, the same rule as nodes that pool memory (`execNodesSplit`). The server stops after its idle time, then the node takes commands again.
J-13: `outside_text_sites_test.go` parses the source and fails when a new call to a text fetcher (page read, link document, YouTube, planner web context) has no outside-text mark, or a new function in the fetch files opens a connection without being listed.
