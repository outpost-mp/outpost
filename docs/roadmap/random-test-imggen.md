---
title: Picture test no longer reads a record beside its save
status: Built (this PR); the failure was on GitHub Windows and was not reproduced
size: S
manual: A Go test; no lab check or e2e script covers it
---
`TestGenerationEndToEnd` loaded the records again while the first picture could still be writing the same file, which on
Windows can read as damaged. It now waits for every picture to end its work first. No change to the product, which reads
these files only at start.
