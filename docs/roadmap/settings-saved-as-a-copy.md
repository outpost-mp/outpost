---
title: Settings are changed on a copy and take effect once they are saved
status: Built; untested on the real cluster
size: M
manual: Nothing new to see. With a full disk, change a setting: the page shows the error, and nothing else happens (links in notifications sent earlier still work, the update check keeps what it knew)
---
Stage D of the controller's design review of 2026-12-24. Saving the Settings page changed the live settings one by
one and then wrote them; when the disk refused, they were read back from the last saved copy. What a setting changes
elsewhere had happened by then and stayed: the links in notifications already sent stopped working, and what the
update check knew was cleared, for a change that was reported as failed.

- `handleSaveSettings` changes a copy. `putSettingsLocked` writes it and puts it in the place of the settings; when
  it cannot be written, nothing was touched, so there is nothing to undo.
- What else has to happen waits in two lists: `placed` runs once the file is written, before the lock is let go;
  `then` runs after that.
- `settingsInEffectLocked` is the one place that tells local-only mode, the trusted proxies and the health limits
  what the settings say; starting, saving and undoing a failed save all use it.
- `TestRefusedSettingsSaveHasNoSideEffects` holds this, beside the round-trip test of every field.
- **Split by group.** The save was one function of 503 lines. `cmd/outpost/settings_form.go` holds the form
  (`settingsForm`), the save itself (`changeSettings`) and one function per group: notifications, planning, chat,
  models, nodes, access and updates. A group checks its fields and changes the copy in one place; it may refuse at any
  point, because nothing is in effect yet. A new setting needs a field, a few lines in its group and a line in
  `settingsFormCases`. The old and the new code were given the same 270 forms, valid and not, from two starting
  states: the answers, the settings and the two side effects were the same.

Other places that save a single setting keep `saveSettingsLocked`, which puts the last saved settings back.

Untested: the real cluster, real Windows and real Macs.
