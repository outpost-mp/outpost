---
title: Outpost on a bad network
status: Built (this PR); untested on the real cluster, Windows and macOS
size: L
manual: Needs links that can be made bad; testing/badnet_drill.py does it with network namespaces (by hand, Linux, as root), and unit tests in link_test.go and transfer/cuts_test.go cover each fix
---
A controller, nodes and browsers were run with ever worse links between them: far away, jittery, lossy, narrow, and cut for a while. A steady bad link was never the trouble. Short cuts and big messages were: work that had been done was lost, and copies and updates ended or hung.

What it stands now, and what it did before (one 4-core machine, fake llama-server, Linux with cubic; `testing/badnet` as the network):

| Link between a node and the controller | Before | Now |
| --- | --- | --- |
| Up to 3 s there and back, up to 30% loss, or down to 16 kbit/s | Works, slowly | The same |
| 50% loss | First to give up: the node is offline a third of the time, chats do not finish | The same |
| Cut for 25 s | Nothing is lost | The same |
| Cut for 40 s | Results lost, "restarted" blamed, chats end with an error | Nothing is lost |
| Cut for 75 s | As above | Commands that still run after a minute are stopped; a finished one keeps its result; a chat is answered by another node |
| Cut for up to 5 minutes | Not measured | The node is back within 16 s |
| A message that takes over 30 s to send (800 KB at 256 kbit/s) | The node is dropped, the result lost | Arrives |
| Model copy, cut for 40 s or reset three times | Fails | Goes on where it stopped |
| Outpost update, cut for 45 s or reset once | "Downloading" for ever | Goes on where it stopped |

- **Only silence counts as gone** (`link.go`). Both ends look at whether bytes still move, not at whether a whole message arrived in 30 seconds. The controller speaks every 10 seconds, and a node that hears nothing for 35 seconds connects again instead of waiting for the system to notice.
- **Reports wait for the controller.** A node numbers its results, output and the ends of copies and loads, keeps them in memory until the controller confirms them, and sends them again after a cut; the controller takes each once. After a minute without the controller, running jobs are stopped and their reports dropped, as before.
- **Waits outlast a cut.** A copy, load, llama.cpp install or pool start goes on when the node is back within a minute and still at it. A node that restarted, or never got the request, ends the wait at once and says which.
- **Downloads go on.** Everything a node fetches from the controller is asked for again from where it stopped until nothing has come for 5 minutes (a job's inputs: 1 minute). Copies between nodes go on inside a chunk, and the last peer left gets 90 seconds to come back. Only one copy of the same thing runs at a time. Refusals, a full disk and a wrong certificate or checksum still end at once.
- **Joining** is tried 4 times. If the code was used up by a try that was cut, it says so.
- **A lost pool helper is named.** llama.cpp stops the whole model when the connection to a helper breaks. The chat and the node's History now name the helper instead of showing a stack trace. The model is back in about 10 seconds.
- **The web UI says when it shows old data.** On a cut link the page went on showing the last state as if nothing had happened. After 30 to 50 seconds it now says that it cannot reach the controller, and it catches up by itself afterwards.

Pools need a good link more than anything else. A 135M model on two machines wrote about 80 tokens a second with under 2 ms between them, 45 at 10 ms, 16 at 50 ms, 3 at 200 ms, 25 at 100 Mbit/s, 4 at 10 Mbit/s and 13 with 1% loss; with 5% loss no answer came within 100 seconds. A cut of 20 seconds is waited out; a reset ends the answer.

An older node or controller on one side works as it did before (`Welcome.Mail`, the `link.mail` feature).

Not changed: a node that is away for over a minute stops its commands; an answer is not taken up again in the middle.
