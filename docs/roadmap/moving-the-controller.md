---
title: Moving the controller
status: Built (this PR); passes on Linux in the cloud (amd64, and an arm64 controller under emulation); untested between real machines, on Windows, macOS and the real cluster
size: M
e2e: move.py
---
A controller with accounts, chats, projects, nodes and a memory pool was moved in every way a self-hoster would try: a backup restored on a fresh folder, the data folder copied, another address and port, another processor type, a backup older than what the nodes had lived through, the old controller started again beside the new one; and its certificate was replaced and left to expire with nodes online and offline. `testing/move_drill.py` repeats all of it on one machine (nine cases, about 6 minutes; nightly as `testing/e2e/move.py`). What a person does is in [moving.md](../moving.md).

## What already held

- A restore or a copy at the same address: every node is back within seconds as itself, the pool forms again, chats go on. Sign-ins and API tokens move with the data.
- A node trusts the controller by its certificate's fingerprint and never looks at its dates, so an expired certificate stops nothing between controller and nodes: they stay, return after a restart, new ones join. A certificate replaced while a node is off reaches that node through the handoff, also across a controller restart.
- A node that the controller does not know (it joined after the backup) is refused and keeps trying; it deletes nothing.
- A second controller on a data folder that is in use ends with a message (`controller.lock`).
- No node goes back to an old controller by itself: it knows one address.
- The controller's own state reads the same on amd64 and arm64, by folder copy and by backup, both ways.

## Found and fixed

- **Joining again made a second node.** The documented way to follow a new address, the Add node command once more, gave the node a new identity; the old entry stayed in the list, offline for good, with the node's settings, pool and history. A node that joins again at the controller it belongs to now keeps its record. It proves that it holds the node's key with a keyed hash of the join code, so the key itself is not sent to wherever a join code leads, and the controller proves the same back, so no other controller can tell a node "you are the node you were" and be brought its key; both proofs name the certificate the code is for (`rejoinProof`, `keptProof`, `handleJoin`; `doJoin` in `node.go`). While the node is connected, a join with its identity makes a new node (a cloned machine). An older controller or node behaves as before.
- **No way to give a node a new address without a join code.** `outpost repin --controller https://HOST:PORT` saves it, only if the controller the node trusts answers there; a running node follows without a restart, also while it is still connected to the old place (`node_move.go`).
- **Nothing told the owner why every node was offline after a move.** The controller remembers where it ran (`where.json`: address, port, machine) and says at the top of the web UI, to admins, when the address given to nodes changed or the data came from another machine, with the command for the nodes and the advice to stop the old controller. The restore prints the port and address the backup's controller had, since those are flags of the service and not in the data (`controller_move.go`).
- **A certificate pushed by the controller could undo a new address** written to `node.json` a moment before, and the other way round: each now changes only its own value in what the file says.
- **A node added after the backup showed nowhere.** The controller answered 401 and wrote nothing. The web UI now names the address of a node that keeps coming with a key nobody knows (a few at most, since anybody on the network can cause it).
- **An older copy did not know it was one.** Every start of a controller gets an id, kept in `where.json` and told to the nodes; a node says which start it last talked to. A start the data does not know means the node has been with another copy (an older backup restored, a snapshot rolled back, the old machine back on its address), and the web UI says so. The node is served as before. It is seen only when the other copy was restarted after the two parted: a backup of a controller that has run without a restart since is not told from the controller itself.
- **A certificate of your own ended without a word.** A notice from 30 days before its end, and after it, that goes away with a new certificate.
- **Restore refused to run without root and systemd**, also with `--no-service`, which only unpacks: a controller run by hand on Windows, macOS or a machine without systemd could not be restored at all. `--restore … --no-service` now runs anywhere and defaults to the folder `outpost controller` uses there.
- **A restore made every script in a project unrunnable**, and the next git export committed that as a change. A backup keeps whether a file may be run.
- **Project repositories in a data folder copied by another account** were refused by git ("dubious ownership"), and its own advice could not help because Outpost turns git's global settings off. The folder a git call works in is named as safe for that call (git 2.38 and newer; older ones still refuse).
- **A restore over a controller that is run by hand** (`--force --no-service`, no service to stop) is refused while that controller holds the data folder.

## Found and left

- **Two controllers with the same data** (the old one never stopped) both run saved and scheduled tasks, send notifications, and write nightly backups; in a shared backup folder each deletes the other's older copies, because a backup's name carries only its date. They cannot see each other. The notice after a move says to stop the old one. A fix would give each restored copy a name of its own in backup file names. For the owner to decide.
- **A controller that learns it is the older copy goes on as before.** It cancels jobs it did not start, removes connector programs it does not know from the node and applies its own settings (run commands on or off, sandbox, idle unload). Holding those back until the owner says "this is the copy to keep" would also hit every wanted snapshot rollback. For the owner to decide.
- **The copied `agent/` folder holds the old machine's programs.** On another processor type a newer one is tried at every start ("exec format error", then it goes on), and a rollback to one can be chosen in the web UI and then fails. Use a backup between processor types (moving.md says so). The update code would have to check what a file was built for.
- **Join codes are kept in memory**, so a code copied before a controller restart is refused after it, with a message that says to make a new one. **Stays** (checked 2026-12-25: the refusal says to make a new code).
- **A model uploaded to the controller is gone after a restore** although nodes hold copies; it has to be uploaded again (downloaded models offer Retry). Nodes go on using their copies.
- **File names Linux allows that Windows or macOS cannot hold** (`a:b.txt`, names that differ only in case) make a restore there stop or overwrite; found by reading, not tried.
- **Old controller to new, without touching a node:** the old controller could send its nodes to the new address before it is switched off. Not built; it changes how a move is done.
- **The certificate Outpost makes for itself** lasts ten years and is not renewed. Browsers only add their date warning to the one they already show.

## Not tried

Real machines, Windows, macOS, the systemd service and its confinement after a move, a real pool (the drill's helper is a stub), tasks and models in the moved folder beyond what the damage drill covers, sign-ins and tokens running out over days (the clock drill covers jumps of the clock).
