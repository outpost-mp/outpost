---
title: Pictures go only to nodes that can run the picture program
status: Built (this PR); untested on the real cluster
size: S
manual: Needs a node whose processor cannot run stable-diffusion.cpp; unit tests replay it (`gen_norun_test.go`)
---
Seen on a real cluster: while the node with the picture model was busy for a moment, the picture went to a node whose
processor is too old for stable-diffusion.cpp. The install ended with "sd-server does not run here" and the picture
failed. The next pictures went the same way, although the failure was known and the first node was free again soon.

**What it does now** (`gen_norun.go`).

- When a node says that the program does not start there (an older processor or glibc, a missing library), the controller
  remembers it and sends no picture there. The picture that found it out goes back in the queue, without counting as a
  try, and waits for a node that can make it.
- The mark ends with a new build of the program, a restart or update of Outpost on that node, a download of an image
  model to it that works, or after a day (an hour when the program was killed or took too long to start). It is kept in
  memory, so a restart of the controller clears it, too.
- When no other node can make the picture, it fails with the reason, and so do the ones queued behind it. A node that was
  connected in the last 10 minutes still counts as one that can. **Retry** tries the node again.
- A node with that mark is not counted among the ones that can draw, and a new picture is refused with the reason when
  no other node is left.

**Found and left.** A picture still fails at once when its node goes offline, or a download on it fails, while the node is
being prepared; Retry sends it again.
