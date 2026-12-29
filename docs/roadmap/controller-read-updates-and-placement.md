---
title: "Whole controller read for bugs: updates and model placement"
status: Built (this PR); untested on the real cluster
size: M
manual: Each fault needs a failing release, a node lost at one moment or a machine that does not wake; unit tests build those (rollout_gaps_test.go, update_trial_test.go, placement_skip_test.go, sleep_test.go).
---
All controller code was read line by line on 2026-12-25, older code included. This is the first set of fixes: how updates are judged and taken back, and how models are placed and nodes woken.

## Updates

- **A release that crashes the controller at start was installed again and again.** The controller went back to the old version by itself, and automatic install put the same one on two minutes later. The version that gives up now leaves a note; the older controller reads it once at its start, holds that version and sends an "Update rolled back" notification (`trialRollbackTarget` in `update_trial.go`, `holdOwnTrialFailed` in `controller_ghupdate.go`). A start that somebody stopped no longer counts as failed. A node that goes back says why through the same note, so an update no longer waits 15 minutes for it.
- **A node removed during its check** held a good version back. Now it does not. A node that goes offline during its check and stays away still stops the update and holds the version, with the true reason: it may be the new version that took it down, and nothing on the node takes it back (`judge`, `wentAway` in `rollout.go`).
- **"It is being rolled back" was said about a node that refused**, because it had running jobs. The controller now keeps new work off it, waits up to two minutes, tries once more, and otherwise says that it could not be rolled back and why (`rollBackCanary`).
- **Update on the controller's own row while nodes were being updated** ended that update without a word. It is refused with the reason (`handleUpdateController`).
- **The built-in node stayed off** when the controller's restart into another version did not happen (`restartFailed` in `shutdown.go`).
- **The PowerShell install script that the controller offers could not work.** It now holds the same pinned command as the Add node dialog (`installPowerShell`).

## Placement and waking

- **A waiting task looked for sleeping machines only once**, so it could wait all night beside one whose hours opened later or that missed its one packet. It now looks on every pass, each node at most once in 10 minutes (`wakeForWork` in `wol.go`).
- **A node that stays off was reported as "did not wake" every 10 minutes.** It is reported once, until it connects or a person presses Wake (`sweepSleepLocked`, `wakeTryLocked` in `sleep.go`).
- **An Always ready model that cannot load was loaded every 3 minutes**, with a notification each time. That node and model now rest for 10 minutes, twice as long after each failure, up to a day; another node or a fallback still fills the role. A restarted node, another llama.cpp build, new model files, a new Hugging Face token or saved roles end the rest (`placement_skip.go`).
- **Undo in Recent model changes** could unload a model a person had loaded since, or leave a memory pool half taken down. It is refused then (`undoRefusedLocked`). Undo of a "kept ready" load was reversed within 3 minutes; the model now stays off that node until a person loads it there or saves the roles. Undo of an Undo goes back instead of emptying the node.
- **Filling the roles went by a look from before the first load**, so a second machine could get a model nobody needed. Role, limit and mode are read again before each load (`roleToFill`).
- An empty node with an attached model server is no longer picked for a role; *Pick best for all* skips a node that an automatic load has just claimed; a paused node, one giving its card to a game, or one outside its hours no longer counts as keeping a role when the last usable node asks to sleep.

**Found and left:** going back to a controller release from before this change can still loop, because that release cannot read the note. The Unload button on a node with an Always ready model has the effect Undo had: the model comes back at the next look. **Fixed since:** [leftovers-dec-29-failed-work](leftovers-dec-29-failed-work.md). An undone load is remembered in memory only, so it can come back after a controller restart. The Ready models card does not say when a model is being left alone.

**Untested:** the real cluster, real Windows (launcher, PowerShell script), Wake-on-LAN, loads that really fail.
