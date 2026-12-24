---
title: Which lock guards which controller field, held by a test
status: Built (this PR); untested on the real cluster
size: S
manual: Tests that read the source (`cmd/outpost/fieldguard_test.go`, `cmd/outpost/settings_roundtrip_test.go`); the one fault they found needs a chat made in the same moment as a person is taken off a project, which no lab check makes happen on demand, and `TestStopWorkOfReadsChatsUnderTheirLock` replays it under the race detector
---
A design review of the controller (2026-12-24) found that the faults of the days before came back wherever a rule
lived only in notes, and stopped wherever a test held it. Two tests already held "locks in one order" and "no
waiting under a lock". Nothing held the opposite mistake, a field that a lock guards being used without that lock,
which had stopped the controller twice and was found both times only because the race detector happened to run
that path. This is the first step of that review's plan; it moves no code.

- **Every field of the `Controller` has its guard written down** (`controllerFieldGuard` in
  `cmd/outpost/fieldguard_test.go`): the main lock, another lock of the controller, a lock of its own, or "set
  before the controller serves anyone". A new field without a line fails `TestControllerFieldsHaveAGuard`, so the
  guard of a new field is a decision and not a comment.
- **A guarded field used with its lock not held fails** `TestGuardedFieldsAreUsedUnderTheirLock`. It walks the
  package with the scan of `TestLockOrder` and also fails on a helper that needs the main lock (a `...Locked`
  method that uses a main-lock field, or one on the list of helpers "called with the lock held") being called from
  a place without it, and on a start-up loader being called later. `TestGuardedFieldScanSeesMistakes` holds what
  it must see.
- **The fault it found on its first run.** When a person was taken off a shared project, or an account was
  switched off, their running work was stopped by going through the list of chats under the main lock. Chats are
  made and deleted under the chat list's own lock. A chat made or deleted in that moment could stop the whole
  controller ("concurrent map iteration and map write"). `stopWorkOf` in `cmd/outpost/projectlost.go` now takes the
  chat list's lock. The code was one day old (the access table work).
- **Every field of the settings form is sent through the save and read back**
  (`cmd/outpost/settings_roundtrip_test.go`): it arrives in the live settings and in `settings.json`, a save the
  disk refuses answers 500 and leaves the settings as they were, and a new field of the form fails the test until
  it has a case. It found nothing wrong; it is there so that the 498 lines of `handleSaveSettings` can be taken
  apart later without a setting getting lost.

## Limits

The scan reads source without types. It sees a field used through the controller itself (`c.jobs`), not a record
that was read under the lock and used after it, and not a call that is deferred. It does not look inside
callbacks, which may or may not run under their caller's lock; the bodies of `go func() {...}()` and
`time.AfterFunc` are looked at. Like `TestLockOrder`, it does not follow a `break` out of a loop or a switch with a
lock held. Two functions whose locking it cannot follow are named in `fieldGuardNotFollowed` and were read by
hand. A pass is not proof.

The review of the finished diff (a fresh Opus reader) found two wrong lines in the table (`copies` and
`localNode` are guarded by the main lock), a `select` left by `break` that the walk took for the end of the
function, and four ways the scan could miss a use inside a helper that is called with the lock held. Each is
closed and has a case in `TestGuardedFieldScanSeesMistakes`.

## Found and left

- "Locked" at the end of a method's name means a dozen different locks in this package (the main lock, a store's,
  a chat's). The scan only trusts the name where the method uses a main-lock field itself.
- 20 helpers are called with a lock held and do not say so in their name (`usableNow`, `loadOptionsFor`,
  `bearerAPIToken` and others, listed in `fieldGuardHeldByCaller`). Renaming them would let `TestLockOrder` check
  them too.
- A settings save that the disk refuses puts the settings back, but two things done on the way stay done: the
  update check's state is cleared when the repository was changed, and notification links already sent stop
  working when the notification address was changed. Both are harmless; applying settings on a copy (a later step
  of the plan) ends them.
- Three fields of the form are not sent by the round-trip test because a change starts work in the background
  (`local_node`, `connector_programs`, `kv_cache`), and `claude_model` because only a listed model is taken. Each
  has tests of its own.

Untested on the real cluster, on Windows and on macOS; nothing here is specific to a system.
