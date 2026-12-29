---
title: Empty paid answers say why, the adviser sees the answer's files, and shared file names are shown
status: Built (this PR); untested against the real Claude and OpenRouter APIs and on the real cluster
size: S
release: 1.0
manual: Covered by Go tests against a stub Claude API (chat_paid_faults_test.go); the live APIs need a key.
---
Three faults from paid tests on the cluster. A paid project answer with nothing in it showed only "empty answer";
it now names the stop reason (`paidEmptyReason`), an answer cut at the limit is marked, and the limit is 32,000
tokens, so thinking leaves room. "Second opinion" in a project chat reads again the files and Artifacts the
answer's notes name (`answerFiles`, `chat_opinion.go`; a paid adviser is still refused when Artifacts were used).
A model without tools asked about a file name that several files share is now shown up to 4 of them and told so
(`namedFiles`), instead of the last one.
