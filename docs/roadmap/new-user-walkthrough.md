---
title: Fixes from a new user's first day
status: Built (this PR); untested on the real cluster, Windows and macOS
size: M
e2e: wizard.py, newuser.py
---
Outpost was installed on clean Ubuntu 24.04 and 26.04 machines (containers running systemd) with only the docs to go by, then used for about twenty everyday jobs. What was confusing or wrong is fixed here.

- **A node removed in the web UI stays stopped.** Its service used to start again every few seconds for good, because the node ended with a plain exit. It now exits as a deliberate stop does and leaves `node.json.removed`, so a restart of the machine does not bring the loop back; a config that is only missing (a disk not mounted yet) is still tried again. `markNodeRemoved`, `stopForGood` (`node.go`, `node_control.go`).
- **Less silent thinking on slow nodes.** In chats a thinking model is asked to answer directly after about 90 seconds of thinking at the node's speed (never under 512 tokens), not only at half the length limit, which was over four minutes on a node without a GPU. A node that was never benchmarked uses the speed expected of its CPU. Tasks are unchanged. `chatThinkBudget`, `chatSpeed` (`chat_limits.go`).
- **Resetting the admin password keeps the other accounts.** `sudo outpost reset-password` with a typed password wrote a user list holding only the admin, so everyone else's account was gone (`runResetPassword`, `install.go`). It also no longer offers a blank answer it would then refuse.
- **No made-up memory.** A small model answered "is there a fact to remember?" with the prompt's own example ("Uses Go 1.26."); such an echo is dropped unless the person wrote about it (`echoesExample`, `memory.go`).
- **Run the tests later.** A task whose tests were skipped because no node allowed commands gets **Run the tests** on its Finished card once one does (`resultActions`, `web/thread.js`; the server's existing `rerun` with `failed`). Before, the only ways were planning again or writing the files again.
- **Messages that name the cause:** a chat with no model says whether there is no node, the model is still downloading, or none is loaded, and who can fix it; GitHub's limit of 60 lookups an hour is named with the time to try again (`errGitHub`); `outpost ask` says when it waits for piped input; buttons that need a text say so instead of doing nothing.
- **Wording that was wrong:** a library model without a stored copy "downloads" rather than "copies"; Model control says what Manual means; the update card no longer calls signed releases unsigned; Add node says what each system gets; people who are not admins no longer see steps only an admin can do; Check cluster hides link tests with one node; the setup wizard shows a failed load under the node's name; section names in the docs match the Settings page; the restore instructions work on a machine that does not have Outpost yet and say what to do when the address changed.

Untested: a GPU node, the Windows service and a Mac after **Remove**, and other browsers than Chromium.
