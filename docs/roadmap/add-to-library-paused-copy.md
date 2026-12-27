---
title: Add to library waits out a pause in the copy
status: Built (this PR); the fault was seen on a real test controller, the fix has not run there yet
size: S
manual: Unit tests cover it (TestAdoptWaitsOutAPauseInTheCopy). By hand, copy a model into a node's models folder with a tool that stops for a second at a time and press Add to library halfway. It is refused, and works once the copy is complete
---
"Add to library" refused a file that grew while it was read. A copy that pauses does not grow in the pause, so half a file was
still recorded, and the complete file was deleted later as damaged.

- A file written to in the last 30 seconds is watched for that long before it is read. A loose file is not moved before that.
- A GGUF file shorter than its own header says is refused, however long the copy pauses.
- A model file that is longer than what was recorded is never deleted. This also saves models that an older version recorded
  half copied: the load fails and says what to do.
