---
title: A question that is answered holds no task
status: Built (this PR); untested with real models and on the real cluster
size: M
release: 1.0
manual: Unit tests (cmd/outpost/project_open_ask_answer_test.go); how real owners and models word answers needs a cluster run
---
A task of the project chat that waits because the owner owes an answer ([plans-follow-owners-words](plans-follow-owners-words.md))
kept that reason after the answer. It now keeps which question it waits for (`Task.OpenAskOf`), and
`cmd/outpost/project_open_ask_answer.go` looks at it every minute, as for plans
([finished-plans-hold-nothing](finished-plans-hold-nothing.md)).

Its plan was made before the answer, so it does not just start. Once the owner answered, a minute has passed and the chats
are done writing:

- **The request names just the choice they took:** the task starts.
- **Anything else:** it is planned again with their answer, and that plan starts by itself like any other of the project chat.
- **It stays for a click, with the reason as it is now,** when the answer may be a no ("no", "later", "skip it"), when
  newer work for the same thing was started since, when the question is gone or was settled by somebody else, when its
  chat read text from outside, when the owner wrote about its plan, and for a task saved by an older version.

Only the owner's own answer counts: a click on a card, or a message at the web UI that reads as an answer. An answer sent
with an API token, over MCP or through a notification link leaves a question of a chat open; to another task's question it
is an answer, but then this task stays for a click.

Limits: what reads as an answer is told by words, mostly English. After "ask me first", every question about the work since
then must be answered.
