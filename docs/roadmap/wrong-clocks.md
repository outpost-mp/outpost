---
title: Wrong and jumping clocks
status: Built (this PR); untested on the real cluster, Windows and macOS
size: M
manual: Needs a clock that can be moved; testing/clock_drill.py does it with a special build (by hand), and clockwatch_test.go covers each fix
---
Controllers and nodes were run with clocks hours and years off, jumping, starting in 2020, and stopped as in a sleep. Nodes coped: they join, stay online and work with any date. The controller did lasting damage to itself from one wrong moment.

- **Nothing old is deleted after a jump.** One start with a date in the future emptied the charts, usage, spending, node history and sign-ins and would have cleaned up tasks and pictures. `clockwatch.go` compares the clock with the seconds counted, the machine's uptime (so a sleep is no jump) and the last time seen before a restart (`clock.json`), and holds everything that is deleted by age for a day.
- **Saved tasks.** A controller that started in 2020 started every saved task the moment time sync corrected it; one that had been ahead planned the next run years away. Plans now survive a wrong start, runs more than an hour late are listed as missed (also after a sleep), and none is repeated when the clock goes back.
- **Waits that would have lasted for years** after the clock had been ahead: the nightly backup, the daily and weekly summary, the weekly model check, the soak and trial of a llama.cpp build, reranking and routing after a failure, a node's watchdog, a token's last use. A result zip made then was served although the files had changed.
- **Certificates, sign-ins and invite links** made with a wrong date are valid at the right one, and do not last longer than they should.
- **Said plainly:** *Clock off* on the node, a line at the top when the controller's own clock is wrong. "3m ago" in the web UI goes by the controller's clock when the browser's differs.
- **Summer time.** Where the clocks change at midnight (Chile, Cuba), a day's run and the summary could be skipped.
- **Tasks that went on while the clock was ahead** (follow-up fix). Only the date a task was made was put right, not that of its last message, its end and its *resolved* mark, so it stayed at the top of the sidebar for years, was never cleaned up and could hide later follow-ups. **Clean up now** and the clean-ups of old chat files and unused models are refused while at least two nodes, and most of them, say the controller is 12 hours or more ahead.

Not changed: with a clock that is wrong but possible, and no nodes to compare with, nothing is said, and after a day it is taken as right. The monthly spending cap counts by the date the clock shows until it is put right.
