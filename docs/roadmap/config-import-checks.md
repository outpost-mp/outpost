---
title: Config import goes through the Settings page's checks
status: Built (this PR); untested on the real cluster
size: S
manual: Import is an admin file upload with no browser script; unit tests cover each rule and the list of fields
---
Importing a config file used to lay every value over the settings and overwrite saved tasks whole. Now `cleanImportedSettingsLocked` (`cmd/outpost/config_export.go`) puts each value through the rule its Settings handler uses (model names, caps, planner names, build tags, idle time, sandbox, health points, placement and roles, notification hours and event names, the update source and its token) and puts back this controller's value for one that no page could have saved. This controller's own state (asked flags, rollback hold, backup switch and folder) is never taken from a file. A saved task already here keeps its owner, run history and chain; only its name, request, schedule and (when allowed) Headless change. A new one becomes the importer's and starts with no history. `TestImportCoversEverySetting` fails when a Settings field is added without saying how an import treats it.
