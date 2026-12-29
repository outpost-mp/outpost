---
title: Nightly backups that cannot remove the wrong copies
status: Built (this PR); untested on the real cluster and on a network share
size: S
manual: Go tests in cmd/outpost/backup_shared_test.go; it needs two controllers and a day between copies
---
Scheduled copies are named `outpost-backup-<time>-<owner>.opb`, the owner being a hash of `secret.key`, so two
controllers can share a folder. Copies without one are removed only if they open with the current passphrase and hold
this controller's key. Older copies are removed only after the new one was read back; a failed one is renamed
`.failed`. That a new passphrase still needs a copy is kept in the settings, so a restart does not lose it.
