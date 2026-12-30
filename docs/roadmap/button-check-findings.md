---
title: The button check keeps its findings
status: Built; tried on the local rig, not on the lab runner
size: S
manual: It is the lab check itself; its report rules are tested by testing/lab_unit_test.py.
---
The lab's read-only UI button check (`testing/lab_uipass.py`, stage `uipass`) lists its findings grouped in the workflow log and keeps the whole list with the run as the artifact `uipass-findings`. Neither names anything of the cluster's (`testing/lab_scrub.py`). Signed in, the check now stores the session cookie under the controller's current name, so live updates and event streams work during the run; before, every one was refused. Untested: the artifact upload on the lab's Gitea.
