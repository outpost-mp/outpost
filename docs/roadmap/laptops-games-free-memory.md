---
title: Laptops pause on battery, games spotted by program, free GPU memory read again
status: Built (this PR); untested on real laptops, with real games and on the real cluster
size: M
e2e: laptop.py
---
Ideas 9, 10 and 11 of the look at similar projects (2026-12-24), approved by the owner on 2026-12-25; for the battery he asked for "pause, finish work" and a way for the user around the pause.

- **Laptops rest** (`node_rest.go`, controller side `rest.go`, readings in `internal/platform/power*.go`). On battery for 30 seconds, or very hot for a minute, a laptop finishes its work and takes no new work. To the controller it is a paused node (`paused_by` is `battery` or `heat`), so every place that spares a paused node spares it, and older controllers understand it. A reading that fails changes nothing for five minutes. Resume (*Work anyway*, or the tray's *Accept new work*) lets it work until it is plugged in or has cooled; that is kept over a restart of Outpost in `battery-ok`. The node setting `work_on_battery` turns resting off. Only machines that say they are portable count: SMBIOS chassis type or the device tree on Linux, the platform role on Windows, an InternalBattery on macOS. So a desktop or a server on a UPS is never paused.
- **Heat** is the kernel's critical trip point less 3 degrees on Linux and thermal pressure 2 or more on macOS. Processor throttling is not used: laptops throttle a little for as long as a model runs. Windows has no reading that is right on most machines, so heat is not looked at there.
- **Games by program** (`node_games.go`, `gpu_yield.go`, `internal/platform/programs*.go`). A program that runs from a store's game folder makes the model go at once, holds it away while the game runs, and a minute after its end the model is back. A model that was already unloaded for idleness is no longer loaded for a request in the middle of a game. The busy-GPU rule stays for everything else. The name of the game stays in the node's log. A pooled model is no longer asked to make room (it was refused every 30 seconds). While a node makes room, chats and tasks no longer pick it for loading a model.
- **Free GPU memory** (`node_freevram.go`). Within 10 seconds of a model server's end, a reading below 90% of the card is taken again until it stands still, for 6 seconds at most, so that the next model is not split for memory that is about to be free. This is the reading that decides how much of a mixture-of-experts model goes to the RAM; other models are fitted by llama.cpp itself.

Not built: a laptop that rests does not unload its model or leave a pool, and a Mac laptop is still kept awake by the node while it rests on battery.

Untested: Windows and macOS readings (written from their documentation), any real laptop, any real game, the pause between a server's end and the memory being free on real cards.
