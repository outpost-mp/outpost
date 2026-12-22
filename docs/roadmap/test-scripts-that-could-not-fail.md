---
title: Test scripts that could not fail, were never run, or did not put things back
status: Built (this PR); the lab and Windows parts are untested on real machines
size: M
manual: test scripts only; checked by running every browser script and the lab suite on a clean local rig, plus testing/lab_unit_test.py.
---
A line-by-line review of `testing/` found 42 problems. This item fixes the ones that hid failures or could harm a cluster.

- **Never run:** eighteen browser scripts were in no list of `testing/run_all.sh`. They are in the nightly list now, and `TestE2EScriptsAreRun` fails for a script in none.
- **Could not fail:** `mobile.py`, `steer.py`, `flow.py`, `chatpage.py`, `chatversions.py`, `browserpass.py` and `browserpass_new.py` only printed page errors or findings; `recall.py`, `stash.py` and `groups.py` passed without the thing they check. In the lab suite: the version check, the upload trigger, failed answers in chats and projects, damaged files accepted without text, and the model server's key when the probe reached nothing.
- **Stand-ins closer to the real thing:** the stub Claude streams its answers as events when asked to and refuses requests the real API refuses, so Outpost's stream reader is run by every planner script; the fake llama-server says 503 while it starts and 404 for unknown paths, and answers a chat that offers tools like any other (which is why `browserpass_new.py` failed every night).
- **Puts the cluster back:** the live tier's restore file says which controller it belongs to and is never posted to another; the Windows install stage installs the node again when it stops half way; the model round trip and the commands switch are put back at once, also after a failure; the unload drill and the pool stage refuse to start when they could not restore what they change.
- **Certificate pin:** the lab scripts check the controller's certificate on every connection (`testing/lab_tls.py`), not only on the first.
- **Rig:** `stop_all.sh` and `soak.py` touch only the rig's own processes, `run.sh up` fails when the rig did not start, and a failed script's settings are put back before the next one (`rigreset.py`).

Left for later: fixed sleeps before one-shot checks, leftovers some scripts keep on the rig (chats, projects, disabled users), and headers that promise more than their script checks.
