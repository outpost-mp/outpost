---
title: A free task that fails its tests is tried another way
status: Built (this PR); untested on the real cluster and with a real model
size: M
release: 1.0
manual: Needs real local models that fail a task; tasks_tries_test.go covers the rules with stand-ins
---
Local tokens are free, so a task on the owner's own models that still fails its tests after its fix rounds starts over
instead of ending there (`tasks_tries.go`). The result is set aside, the files go back to before the request, and one agent
does all of it from the person's words, without the plan. A third try goes to another model at least as strong. Copies of
the same prompt on weaker nodes won 4 of 63 times, so every try differs in its way of working or its model.

- **Referee:** the tests as the first try wrote them. Weakened ones are put back before a pass counts, and a run that counts fewer tests than before is no pass. If no try passes, the one with the most passing tests is kept and reported as failing.
- **Limits:** three tries, one hour for the later ones together, two fix rounds each. Every model call waits its turn. None with a paid planner, while another task of the project waits, or without tests.
- **Interrupted:** Stop, a pause and a restart of the controller put the best finished result back.
- **Does not help** when the result is wrong and its own tests pass, which was so for 9 of 10 wrong tasks of the 15 task run with a local planner (build 651). That needs a check that does not come from the plan.
