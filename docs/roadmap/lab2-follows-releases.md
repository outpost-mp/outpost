---
title: The second lab cluster takes and soaks each stable release
status: Built (this PR); run on the local rig only
size: S
manual: It is the lab's own wiring, switched on with the Gitea variable OUTPOST_SOAK=releases; when it updates, checks, soaks or rests is unit tested in testing/lab_unit_test.py.
---
The days-long soak had to be switched on and off by hand, and with it off the second cluster stayed on an old version. With `OUTPOST_SOAK` set to `releases`, `testing/lab_soak.py` installs each new stable release, runs the smoke, inspect and features checks (tier `write` included, which is fine on a throwaway cluster), soaks it for a day and then waits for the next. A failed update is tried again after 6 hours, not every half hour.

Untested: the second cluster itself.
