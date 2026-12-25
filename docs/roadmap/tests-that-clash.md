---
title: Tests that clash with the one before
status: Built (this PR)
size: S
manual: None; a change to the tests
---
The second half of "Tests that fail at random". Two more reasons for a red check that has nothing to do with the change:

- **Work left by one test read a setting that the next test changed.** The race detector reported it only when the two
  happened to run one after the other, and blamed the wrong test. The settings and functions that work in the background
  reads (the free disk space, the graphics card's readings, the time a chat sees, how often a node looks at its address
  and others) are now held in a `swappable`, which can be changed while something else reads it. Outpost works as before.
  `sh testing/leftovers.sh` finds such pairs: it writes every variable that some test assigns after every test (not single
  elements or fields).
- **Waits of 1 to 5 seconds**, which a busy machine can outlast. They now share one limit of 20 seconds, and a few tests
  that judged by the clock wait for the event itself or count requests.

No test asks the real OpenRouter any more; one did, and passed whatever came back.
