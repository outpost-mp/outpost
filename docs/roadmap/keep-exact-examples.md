---
title: Keep the request's exact examples, and do not let fix rounds bend the tests
status: Built (this PR); untested with a real model
size: S
release: 1.0
checks: tasks.grade
---
Two wrong results from a local model on the lab cluster (2026-12-30). The request showed an output line as `outpost 2h 05m`, the plan retold it as a looser format, and the program printed `2h 5m`. In another task the program printed finished JSON lines inside quotes, and the fix rounds changed the tests until they expected just that.

- **Examples** (`tasks_exact.go`): the request's code blocks, and the sentences that quote input, output or a command in backticks or double quotes, are put after the planner's instructions in every worker, test-writer and reviewer prompt, and in the fix prompts, as the person's own words that win. At most 8, 900 bytes. Only the current round's request.
- **Fix rounds that change expected values:** a round that takes a value out of a test file, drops or skips tests, or leaves fewer checks is noticed. With a free planner the files are put back once, the round does not count, and the next one is told what was changed and to fix the code. A second change stands (a weak model's tests are often wrong themselves), and the result names the files. It does not happen when every new value is shown in the request and no removed one is, or when the request asks to fix the tests. A paid planner is only noted: another round would cost money.
- **Limits:** the check reads values written out in the test file (strings and numbers). It does not see an expectation changed through a variable or a data file, and it cannot say which side is right. A real correction costs one extra test run and fix round.

**Untested:** a real model, the lab cluster, Windows and macOS nodes.
