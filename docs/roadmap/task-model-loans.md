---
title: A task's models go back after a restart, and only when they are still the task's
status: Built (this PR); untested on the real cluster
size: M
manual: Needs a controller ended at the right moment and nodes that come back late; unit tests build each saved state and run the check on it (`task_loans_test.go`).
---
With **Pick models for each node**, a task loads a model on a node and the node's previous model goes back when the task has ended. That
put-back ran once, inside the task's own run, and went by the task's list of changes. So a model stayed on the node for good when the
controller ended during the put-back, when a task that waited for Resume (or stood in line) was stopped or deleted, when a follow-up plan was
approved first (it cleared the list), and when the node was offline or busy for half an hour at that moment. It also read a node that had
not reported yet as "changed by hand", and a model a person had loaded again under the same name as the task's.

**Design.** The node's saved record is what a put-back goes by, not the task.

- When a task's load starts, the node's load settings (`NodeRec.LoadPrefs`, in `nodes.json`) get a note, the **loan** (`TaskLoan`,
  `task_loans.go`): which task, which model, and the load settings of what the node ran before.
- Every other load or unload replaces or clears those load settings: the Load and Unload buttons, a chat that loads a model, hands-off
  placement, pooling, an attached server. The loan goes with them, without any of that code knowing about it. So "somebody else changed
  this node" needs no guess: no loan, nothing to put back, and the model stays. This also covers a person loading the same model again.
- A node holds one loan. A second task that changes the node takes over the first one's "before" and names the first task too, so the
  node goes back to what it ran before any task, in one load, once every task named has ended (the later task's load may have failed
  before it reached the node, and then it is still the first task's model that runs there).
- The loan notes whether a load of a task's model was ever sent to the node (`Sent`, written to disk right before the send). A node checks
  a model file for minutes before it switches, and reports its previous model meanwhile, so "it reports its own model" proves that nothing
  is on its way only when nothing was sent.
- One check (`loanPass`, twice a minute and whenever a task ends, is stopped or deleted) is the only place a model is put back:

| What the check finds | What it does |
| --- | --- |
| The task has not ended (running, waiting for an answer or for approval, interrupted and waiting for Resume, a follow-up under way) | Nothing; the model stays for the task |
| The task ended, or is deleted, with "put the previous models back" off | Takes the loan off; the model stays |
| The node is offline, has not reported since it connected, connected less than 2 minutes ago, or is restarting | Looks again later (a node that restarts loads its last model again by itself, and reports none until then) |
| A call is running on the node, it is paused, a model is being set up, or its GPU is lent to another program | Looks again later |
| Something used the node after the task ended and less than 10 minutes ago, or a chat answered with the loaded model less than 10 minutes ago | Looks again later |
| The controller started less than 10 minutes ago | Looks again later (who used the node before the restart is not known) |
| The node runs the task's model (or that of an earlier task whose loan this one took over), or none | Puts the previous model back with its old settings, or unloads when it had none |
| The node reports its previous model, and no load of a task's model was ever sent to it (a download or copy failed first) | Sets the load settings back; nothing is sent |
| The node reports its previous model after a task's load was sent (stopped, cut off, failed, or a put-back that failed) | Loads the previous model again: a newer load replaces one that waits, and only the node's word that it is loaded ends the loan |
| The node runs something else, or a server of its own | Takes the loan off; the model stays |
| The previous model fails to load | Tries again after 5 minutes, three times in all, then leaves the node as it is |
| The previous model is no longer in the library, or 7 days have passed since the task ended (counted anew from each controller start) | Takes the loan off; the model stays, and the card says why |

- During the put-back the loan stays on the node, inside the previous model's load settings, until the load has worked. A controller
  that ends in between finds it again and carries on. For a node that had no model the unload is sent first and the settings are cleared
  after the node has said that it ran (or reports no model), so a cut between the two, or a lost message, unloads once more.
- The task's list (`ModelSwaps`) is now only what the card shows. A follow-up round lists the nodes that still run a model from an earlier
  round. A change whose node no longer carries the task's loan is marked "left loaded" when the task's run ends and at start-up; a load that
  was under way at a restart is marked loaded if the node reports the model, failed if not.
- A run that starts while a put-back for its task is under way (Try again in that moment) waits for it and then picks and loads its
  models anew. A node that had reported no model when the task's load began goes back to the model its load settings named if it had
  only just connected or not reported at all (it was still loading that model again), and to no model otherwise. The loan is written to disk before the node is told to load. The **Clean up** preview keeps the model a node goes back to.
- **Older nodes** need nothing new: the check reads the loaded model from heartbeats and sends the same load and unload messages as before.
  The loan is taken off the load settings before they are sent (`loadPipeline`), because a node saves what it is sent and keeps nothing of a task.
- **Older saved data.** Models an earlier Outpost had loaded for a task have no loan. They are left loaded and their cards say so: nothing
  tells them apart from a model a person loaded since. An older controller that reads `nodes.json` drops the loans (after a rollback the
  models stay).

Changed on purpose: a put-back that failed (node offline, node busy) is now tried again instead of never; a node in use by others after
the task ended keeps the task's model until it was left alone for 10 minutes; a deleted task's nodes get their models back.

Found by the review of the first cut and fixed, each with a test: a Stop while the node was still checking the file dropped the loan before
the model arrived; a second load that failed made the loan forget the model that was really there; Try again during a put-back ran without
its models; a node that had not reported yet was noted as having had no model. A second review found, and this fixes: a put-back
took a model from an earlier task that was still running after a later task's load had failed; "already loaded", said to somebody who
asked for the node's own model while the task's was on its way, ended the loan; a put-back that failed before it was sent was taken as
proof that nothing could arrive; a run started in the instant a put-back finished did not pick again.

Found by the bug hunt of 2026-12-25 ([bug-hunt-2026-12-25b](bug-hunt-2026-12-25b.md)) and fixed: a later task with **Pick models for each
node** that found a node already on its pick (the model an earlier task had loaded, not yet put back) loaded nothing and so had no loan;
the node went back to its previous model, or to none, as soon as the earlier task had ended and the node was left alone for 10 minutes,
for example while the later task waited for an answer. Such a task is now named on the loan too (`joinLoans`); whether the model stays at
the end is still the choice of the task that loaded it. A task that picks models also waits for a put-back that is under way on any node
before it plans, because such a node still reports the model that is about to go.

Left: a model unloaded from the node's own tray menu looks like one that crashed, so the previous model is still put back; three
controller restarts during one slow put-back count as its three tries; an ordinary user's node list shows the id of the task a node is
on loan to; when two tasks share a node, only the later one's "keep the models" choice counts, also when it is the earlier one's model that runs there; a node whose own model
is reloaded at the end of a task whose load was sent but failed loses that model's warm state once;
a task whose run never ends after Stop keeps its models; the wording on the card is not on the Nodes page (a node does not show that it is
on loan). Untested: the real cluster, a real restart in the middle of a put-back, Windows and macOS controllers.
