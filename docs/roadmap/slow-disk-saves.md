---
title: A disk that stalls no longer freezes every page
status: Built (this PR); untested on the real cluster, on Windows and on macOS
size: M
release: 1.6
manual: The Go tests slow_disk_test.go and saveguard_test.go cover it; testing/crash_drill.py, damage_drill.py and disk_full.py were run by hand
---
Every page and every message from a node needs the controller's main lock for a moment. Some records were written and flushed to disk while that lock was held. On the lab's Windows machine single saves took up to 32 seconds; there, one changed setting would have frozen the whole web UI for as long.

A test that stalls the disk in the middle of a save showed it: of 13 kinds of change, 11 made every other page wait (settings, price of power, pause all, account made, changed and deleted, a person's own settings, model pinned and paused, saved task made and deleted). Now none does.

**What moved out of the lock** (`asyncwrite.go`): settings, accounts, model records, saved tasks, the messaging links, the image settings, the clock's record. The state of Hermes and OpenClaw is still saved with their own lock held, but the pages no longer wait for that lock.

**What did not change:**

- Nobody is told "saved" before it is on disk. The request that made the change waits for the disk; everybody else goes on.
- Saves of one file land in the order of the changes (one writer per file, the newest contents win).
- A changed setting that cannot be saved is reported and not in effect. The new values are made on a copy and put in effect once they are on disk (`saveSettings`). If something else changed the settings meanwhile, the change is made again on top of that, so neither is lost. Two people who save settings at once take turns.
- What stays in effect although the disk did not take it (an account that was switched off, a model's state) is kept in memory and saved later, as before.
- A model that is deleted while its record is being written does not come back.

**A small difference:** a new setting takes effect when it is on disk, not a moment before. A folder removed from the network model folders is remembered if a scan adds a model from it at that very moment.

**The rule is checked:** `TestNoSavingUnderMainLock` reads the source and fails when a save, or waiting for one, is put under the main lock or under a lock that is taken inside it.

**Left as it is, on purpose:** renaming a deleted model's folder, making a model's folder and removing the parts of an upload still happen inside the lock. They must happen in the same step as the change in the list, or a model added again under the same name could lose its files. They flush nothing themselves, so they are quick unless the disk answers nothing at all. One case can still wait: a model is deleted whose record could not be saved before, just while that save is being tried again on a disk that stalls. Chats, tasks, projects, groups, connectors and pictures are saved with a lock of their own: a stalled disk holds up that one chat or task, not the others.
