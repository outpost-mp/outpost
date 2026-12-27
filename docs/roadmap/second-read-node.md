---
title: Second read of the node code, everything but running commands
status: Built (this PR); untested on the real cluster, real Windows and macOS
size: L
manual: Unit tests replay every fault on Linux with stand-ins for llama-server, sd-server, uv, systemctl and the graphics card. By hand, press Pause twice on a model download, and run Tune on a model bigger than the graphics card
---
The node code was read line by line a second time on 2026-12-26 and 27, with an eye on what happens between two functions: the
second try, the restart in the middle, the answer that comes late. The part about running commands is in
[second-read-commands-sandbox](second-read-commands-sandbox.md).

**Fixed: models and saved chats**

- **"Add to library" on a file still being copied to a node** recorded half of it. The complete file then looked damaged and was deleted. It is refused now, and "Add new models" for network folders waits until a file stops growing.
- **A model found on a node** could end up in no list at all when the connection dropped, or the button was pressed twice, while the node read it.
- **Pause** left a second request for the same model running, and did nothing while a resumed download read what it already had.
- A stopped download could be offered as a found model, and the clean-up did not delete it.
- Unload during a copy from another node was reported as a failed model.
- The first chat on a model waited for a long task although a slot was free. The node now asks llama-server which slots the task has and takes another. A chat whose answer was stopped lost its saved cache.

**Fixed: servers and the graphics card**

- **A graphics card that went away under a running server**: llama-server stays up and answers "Compute error." to everything. The server is started again and the request asked once more, for chats, embeddings, re-ranking, speech and decisions. Pooled models are left alone.
- Embeddings and speech failed a whole document or recording when their server was stopped under them, and a slow embedding model never got ready because each cancelled search stopped it.
- A picture server that hung after its first picture was kept, and every later picture failed.
- **Installing vLLM**: 90 minutes was too short for a slow line (now 6 hours), the node could go to sleep in the middle, a restart left up to 9 GB and `uv` running, and a lost request blocked every later install.
- Tune failed for a model without experts that is bigger than the card. "Re-check" of the card showed the old measurement. Mesa's NVK driver was reported as a missing driver.
- A picture reported the memory of a bigger one before it.

**Fixed: jobs, updates and installing**

- **Stop** did not reach a node that was away at that moment, or threw away the result of a job that had just ended.
- **Tests and other work cut off by a node's restart or Quit** counted as cancelled. They go to another node now.
- One empty file among very many lost all of a build's files. Fetched files stayed 30 minutes on a node that had reconnected.
- **Node updates**: one cut off by a power loss stayed at "downloading" for ever; a refused rollback turned into "updated"; an old failure was reported again at each reconnect.
- A restore that failed left the controller stopped. `outpost reset-password` said the password was changed on a full disk, and a controller that was still stopping could undo it.
- `install controller` took a `--listen` or `--advertise` the controller cannot run with.
- The tray said "starting" for ever; on Windows it started a removed node again every 30 seconds.

**Found and left**

- Loading: a server started again while the card is still away runs on the processor. (Fixed since: the node looks for its card before such a start, and the controller loads the model on the card again once it is back; `cardLook` in `cmd/outpost/node_llama.go`.)
- The speed check of a graphics card keeps the result of an older llama.cpp build of the same kind. Measuring each new build costs about a minute.
- The re-ranking model is paused for 10 minutes after one slow search but stops after 5 idle minutes, so a slow node may never re-rank.
- An update of the controller waits until a node has read a found model. A crash of the controller at that moment still leaves the model in no list.
- A file over 1 MB collected with Run command downloads empty from the dialog (`web/dialogs.js`). Fixed since: [web-again-browsers](web-again-browsers.md).
- A build cut off by a node's restart is not tried on another node.
- Windows: more than 64 processor threads show as one group. Intel Macs ask `system_profiler` at every hardware look.
- Model names with spaces or letters outside English are skipped when looking for files on a disk.
