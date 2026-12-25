---
title: Read of the code that the close reviews skipped
status: Built (this PR); untested on the real cluster
size: S
manual: Faults of timing in the controller; unit tests cover them (`unstore_files_test.go`, `TestMCPLookOfAConnectorRemovedMeanwhile`, `TestUnknownNodeNotice`), no lab check does
---
The second and third close reads of the risky code left some files unread. They were read line by line on 2026-12-24, with
the newer files in the same areas that had only been looked at as part of their own pull requests. About 12,500 lines:

- programs as connectors on both sides (`cmd/outpost/controller_mcp.go`, `cmd/outpost/node_mcp.go`, `internal/mcprun`,
  `internal/mcppkg/lock.go`, `internal/gate`);
- scripts that call tools (`internal/toolscript`);
- the model store on the controller (`cmd/outpost/controller_models_store.go`);
- share links (`cmd/outpost/taskshare.go`);
- a controller that moves and a node that joins again (`cmd/outpost/controller_move.go`, `cmd/outpost/node_move.go`, the join
  in `controller_nodehub.go` and `node.go`);
- deleting an account (`cmd/outpost/user_delete.go`);
- state that could not be saved, finished files and folder swaps (`internal/store/unsaved.go`, `internal/store/durable.go`);
- the install command and the unit migration (`cmd/outpost/install.go`, `cmd/outpost/install_migrate.go`).

## Fixed

- **A model stored on the controller again right after its copy was freed lost its files and still showed as stored.** Freeing
  the controller's copy deleted the files one second later, by name, whatever they were by then. A download started within that
  second (Store on controller again, the command line client, a script) had its new files deleted under it: the model said
  "ready" on the controller with no file there, and nodes that copied it from the controller failed. The files now go as part of
  the model's own run: after the cancelled download has exited, before any later download starts, moved aside under the lock
  that tells whether the model is still the same one and still not stored, and deleted after it (`dropStoredFiles` in
  `controller_models_store.go`).
- **Looking up the update of a program connector crashed the request when the connector was removed meanwhile.** The node and
  the registry are asked first, which can take minutes; the answer is now "gone" (`handleMCPLook`). Adding, changing and
  refreshing a connector had the same fault after reading its tools (`writeConn` in `connectors.go`).
- **Notices about node keys nobody knows stopped for good after five.** The limit is there so that a stranger cannot fill the
  list, but it was never reset, so after the first five had been read and dismissed a node that turned up later (one that joined
  after the backup a controller was restored from) was not said any more until a restart. Dismissing the notices resets the count
  (`dismissMoveNotes` in `controller_move.go`).

## Found and left

- A folder with `%` or `$` in its name given to `outpost install` (`--data`, `--allow-write` is handled) is written into the
  unit's `ExecStart=` as it is, and systemd reads both characters as its own. The unit is also read back by the installer and
  the migration, so escaping them means changing both directions; such folder names are very rare on Linux. **Fixed since** by refusing such a folder at install: [leftovers-nodes](leftovers-nodes.md).
- When a node reconnects in the instant a program is being started for a person, the run can be recorded with the old
  connection and is then ended with it although it runs on the new one. The person's next call starts it again. **Stays:** the person's next call starts the program again.
- Removing a model whose folder cannot be moved aside (Windows, a file still open) deletes it by name a moment later after
  checking that no model has that name again; a model added in that very moment could lose files. A Linux controller always
  moves the folder. **Stays:** only a Windows controller, and it needs one to try a fix.
- A node drops a call to a program without an answer when 32 calls to it are already under way; the controller then waits for
  its own time limit. The program runner refuses the ninth call with an answer, so this is not reached. **Stays:** not reached.

- Eight scripts that each wait for a person's yes to a tool call hold every place scripts have on the controller, and a ninth
  waits without a word until one of them is answered or stopped (`scriptSlots` in `chat_script.go`). **Fixed since** (a script that waits for its person holds no place): [leftovers-controller](leftovers-controller.md).

## Read, no fault found

The check of a package list against npm and PyPI, the network gate's reading of a TLS greeting and its name answers, the
script interpreter's limits and its child process, the proofs of a second join, share links, the order in which an account's
data is deleted, the retry of unsaved state, the confined unit and its check.

Not read here, because other work was on them at the time: the update, release, install-script and llama.cpp download code
(`controller_addnode.go`, `node_runtime.go`, `controller_update.go`, `update.go`).
