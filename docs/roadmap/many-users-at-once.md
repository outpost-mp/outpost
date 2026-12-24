---
title: Fair and correct with many people at once
status: Built (this PR); tested with 20 accounts on a cloud machine with stand-in models, untested on the real cluster
size: M
e2e: manyusers.py
---
Twenty accounts, each with two browsers and an API token, used one controller and three nodes at the same time, with the race detector on. Nothing was mixed up or shown to the wrong person, there were no data races and pages stayed under 5 ms. The queues were the problem.

- **Taking turns.** Nothing decided who got a node that came free: whichever waiting request looked first took it, so somebody could be passed over until the request gave up after 5 minutes, one person with a dozen requests got nearly every slot, and a task, which looked every 2 seconds, lost to chats. Now everything that needs a model stands in one line and people take turns (`fairline.go`): chats, API requests, planners, subtasks, reviews and model loads. Best-of-N copies only use nodes nobody waits for.
- **Waiting says where you are.** A waiting chat shows how many answers go before it. It gives up when the line has not moved for 5 minutes (API: 2 minutes) instead of when the clock runs out just before its turn.
- **Signing in.** Forty people signing in at once from one address, as behind a reverse proxy, locked everyone out: a sign-in still being checked counted as a wrong password. And a browser signed in as a plain user could not sign in as somebody else or open an invite link ("only an admin can do this").
- **Searches wait for one batch, not for a whole document.** Indexing held a node's embedding model for up to 512 texts at a time, and a search waited behind it.
- **Pictures** go one per person in turn, so a batch of 50 no longer goes before everybody's first. **Comparisons and scripts** are limited per person; two people's scripts waiting for a yes used to stop everybody's.
- **Spread out.** With Auto, every task was planned on the same node and most tests and builds ran on the first node that runs commands. Both now go to the least busy one that is as good.

There is no setting and no priority for admins. There is still no limit on how many commands run at once on one node.
