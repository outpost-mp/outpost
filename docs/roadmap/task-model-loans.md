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
- A node holds one loan. A second task that changes the node takes over the first one's "before", so the node goes back to what it ran
  before any task, in one load, when the later task ends.
- One check (`loanPass`, twice a minute and whenever a task ends, is stopped or deleted) is the only place a model is put back:

| What the check finds | What it does |
| --- | --- |
| The task has not ended (running, waiting for an answer or for approval, interrupted and waiting for Resume, a follow-up under way) | Nothing; the model stays for the task |
| The task ended, or is deleted, with "put the previous models back" off | Takes the loan off; the model stays |
| The node is offline, has not reported since it connected, connected less than 2 minutes ago, or is restarting | Looks again later (a node that restarts loads its last model again by itself, and reports none until then) |
| A call is running on the node, it is paused, a model is being set up, or its GPU is lent to another program | Looks again later |
| Something used the node after the task ended and less than 10 minutes ago | Looks again later |
| The loan is from before this run of the controller, which started less than 10 minutes ago | Looks again later (who used the node before the restart is not known) |
| The node runs the task's model, or none | Puts the previous model back with its old settings, or unloads when it had none |
| The node already runs its previous model (the task's load never happened, or the put-back was cut off after the node had it) | Sets the load settings back; nothing is sent |
| The node runs something else, or a server of its own | Takes the loan off; the model stays |
| The previous model fails to load | Tries again after 5 minutes, three times in all, then leaves the node as it is |
| The previous model is no longer in the library, or 7 days have passed since the task ended | Takes the loan off; the model stays, and the card says why |

- During the put-back the loan stays on the node, inside the previous model's load settings, until the load has worked. A controller
  that ends in between finds it again and carries on. For a node that had no model the unload is sent first and the settings are cleared
  after, so a cut between the two unloads once more.
- The task's list (`ModelSwaps`) is now only what the card shows. A follow-up round lists the nodes that still run a model from an earlier
  round. A change whose node no longer carries the task's loan is marked "left loaded" when the task's run ends and at start-up; a load that
  was under way at a restart is marked loaded if the node reports the model, failed if not.
- **Older nodes** need nothing new: the check reads the loaded model from heartbeats and sends the same load and unload messages as before.
  The loan is taken off the load settings before they are sent (`loadPipeline`), because a node saves what it is sent and keeps nothing of a task.
- **Older saved data.** Models an earlier Outpost had loaded for a task have no loan. They are left loaded and their cards say so: nothing
  tells them apart from a model a person loaded since. An older controller that reads `nodes.json` drops the loans (after a rollback the
  models stay).

Changed on purpose: a put-back that failed (node offline, node busy) is now tried again instead of never; a node in use by others after
the task ended keeps the task's model until it was left alone for 10 minutes; a deleted task's nodes get their models back.

Left: a node whose model is changed from its own menu to the same model as the task's cannot be told apart (the controller sees no load);
a task whose run never ends after Stop keeps its models; the wording on the card is not on the Nodes page (a node does not show that it is
on loan). Untested: the real cluster, a real restart in the middle of a put-back, Windows and macOS controllers.
