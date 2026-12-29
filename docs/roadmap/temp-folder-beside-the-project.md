---
title: A command's temporary folder is beside the project, not in it
status: Built (this PR); untested on the real cluster
size: S
manual: Unit tests; run testing/node_check.sh in a task on a real node
---
A project's own tests often go through all of its files. The temporary and home folder of a command was `.outpost-tmp` in the project's folder, so such a test found files there that came and went while it looked, and failed. It is now `<job folder>.tmp`, beside the job's folder, for every project and command. The next command of the same task still finds it, no other job can read it, and it is deleted with the job's folder. A tool that moves a file from the home folder into the project must be able to copy it, as before from the temporary folder, because the two can be separate mounts.

Six tests of this repository failed on real nodes and showed two more faults:

- Where `/dev/shm` is a link, as on some older systems, shared memory that another program had open counted as left over by a command and was deleted (`inUse`).
- A machine rolled back to an old version, with a program in `/usr/local/bin` that is newer than that version, took a copy of it and so ended the rollback when the old version did not start once (`adoptBinary`).

The other four were the tests' own: a temporary folder that is a link, a real graphics card, a newer `head` that moves data inside the kernel, and one that a short temporary folder had already repaired. `testing/node_check.sh` leaves out none of them now.
