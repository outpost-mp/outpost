---
title: Mutation testing, and tests for what it found
status: Built; runs on the build machine only
size: L
release: 1.5
manual: Go unit tests, and a tool that is run by hand (testing/mutate); nothing here needs the cluster
---
Tests for the tests. `testing/mutate` breaks the code on purpose in about 66,000 small ways (a condition always true, a boundary moved by one, a check left out, a statement removed, an error swallowed), one at a time, and lists the breaks that no test notices. How to run it, and why only on a machine that can be thrown away, is in `testing/README.md` ("Mutation testing"). It is not part of CI.

The first round (December 2026) tried about 9,400 breaks in the risky areas (sign-in and accounts, the link between controller and nodes, pooling, copies between nodes, updates and rollback, backups, certificates, the sandbox, local-only mode, encrypted chat caches) and 6,000 picked at random from everything. Of the random ones, 45% were noticed before and 47% after: the new tests are aimed, not spread.

New tests, by what would have gone wrong unseen:

- **Accounts and sign-in** (`accounts_gaps_test.go`): lockout, sessions, tokens, invite links, who may call what.
- **Controller and node link** (`node_link_gaps_test.go`): join codes, first messages, reconnects, how jobs end, numbers out of range.
- **Pooling and copies between nodes** (`pool_gaps_test.go`, `transfer/gaps_test.go`): when a pool is started again, refusals, helpers let go in order, bad or odd peers, expired grants.
- **Updates, rollback, pausing, backups** (`update_gaps_test.go`, `internal/store/backup_gaps_test.go`): which version is chosen, copies that cannot be trusted, checksums, a full disk, damaged backups, files that would land outside the folder.
- **What outsiders can reach** (`outside_gaps_test.go`): share links, connector sign-in (OAuth), workspace names, chat cache files.
- **Sandbox, local-only mode, node lock** (`internal/sandbox/gaps_linux_test.go`, `internal/netguard/gaps_test.go`, `internal/platform/nodelock_test.go`): refusing what the kernel cannot enforce, the fallback without network namespaces, no proxy in local-only mode, two nodes on one folder.
- **From the random sample** (`sample_gaps_test.go`): text from outside marks an answer, changes survive a restart, deleting removes the files, a failed command or build never looks like a pass, one person's data stays out of another's view.

One bug was found and fixed: the time a share link was last opened was written to disk one view late, so after a restart a link opened once showed as never used (`shareLookup` in `taskshare.go`). One loop of the pool keeper was split into `poolKeeperPass` so that a test can call it; its behaviour is the same.

## Second round

The second round (also December 2026) went through what the first one left: document readers, model tuning and the start-up of llama.cpp and vLLM, the command line client, saving and restoring chat caches on a node, SSH servers, and how the controller loads a model on a node. About 6,850 breaks were tried in documents, the command line client, chat caches, SSH and loading: 48% were noticed before and 65% after. Among them, loading a model went from 41% to 78%, SSH commands from a chat from 48% to 81%, and the command line client from 41% to 66%. In llama.cpp and vLLM start-up, breaks often hang until their time limit, so only a part was tried before the tests were written; the controller's side of tuning went from 15% to 82% and of vLLM from 37% to 67%.

- **Loading a model** (`model_load_gaps_test.go`): what is told to which node and in which order, copies and downloads that fail, refusals that must leave the running model alone.
- **Chat caches on a node** (`chat_cache_gaps_test.go`): when a cache is saved, restored, refused and deleted, damaged or foreign files, the disk limit.
- **SSH servers** (`ssh_gaps_test.go`): the host key check, who may run what, time limits, cut output.
- **Start-up, crashes, vLLM and tuning** (`node_start_gaps_test.go`, `model_control_gaps_test.go`): the command line llama.cpp gets, falling back after a failed start, a crashed model server, tuning that keeps or drops a setting, trials of a new llama.cpp build.
- **Document readers** (`document_gaps_test.go`): text in the right cell, row and order, for Word, Excel, PowerPoint, OpenDocument, RTF, EPUB, email and PDF files made in the test.
- **Command line client** (`cli_gaps_test.go`): exit codes for every way a wait or a command can end, refusals never pass as success, the right node and model, whole downloads, the remembered certificate.

Bugs found and fixed:

- An email whose text is HTML lost all of it when a mailing list had added a plain-text footer, or when its plain-text part was empty.
- In Word 97-2003 files, the result of a field inside another field's code showed up as text.
- In Excel files, the phonetic reading of a Japanese cell was glued to its text.
- `outpost models load` of the same model again dropped the "split across GPUs" setting that it says it reuses.
- When the controller's certificate had changed, the command line client advised `outpost repin`, which is for nodes, and `--trust`, which does not help there. It now says what to do.
- Unpacking files with the command line client ignored an error on closing a file (a full disk or a lost network drive can show up only there).

Text from PDF files was the largest thing the tests showed; it has its own item, `pdf-text.md`. Known and not fixed: an empty cell in a Word 97-2003 table ends the row early.

## Third round

The third round (December 2026) went through connectors and their sign-in, saved HTTP APIs, programs as connectors (local MCP servers) on the controller and the node, Outpost's own MCP server, skills, memory, the knowledge store (Stash), search in earlier chats, notifications and saved tasks. About 9,600 breaks were tried before the tests were written, of which 52% were noticed, and 8,300 after, of which 79% were (for the largest part of the local MCP code a random sample). Saved resources went from 35% to 73%, notifications from 50% to 81%, connectors and their sign-in from 63% to 84%, and Outpost's MCP server from 40% to 77%.

- **Connectors, their sign-in and HTTP APIs** (`connectors_gaps_test.go`, `connectors_oauth_gaps_test.go`, `http_apis_gaps_test.go`): what survives a restart, a secret never follows a changed address, refusals, what a chat may call.
- **Programs as connectors** (`controller_mcp_gaps_test.go`, `node_mcp_gaps_test.go`, `internal/mcppkg/gaps_test.go`, `internal/mcprun/gaps_test.go`): why a node cannot run one, runs end with the right link and reason, the limits per person and node, sites in the owner's own network, failed installs and updates.
- **MCP client and Outpost's MCP server** (`mcp_gaps_test.go`): odd and oversized answers, who gets in, paid planners and held plans stay out of an agent's reach.
- **Skills, memory and saved tasks** (`skills_gaps_test.go`, `memory_gaps_test.go`, `saved_tasks_gaps_test.go`), **knowledge and search in chats** (`stash_gaps_test.go`, `recall_gaps_test.go`), **notifications** (`notify_gaps_test.go`): damaged files, failed saves, limits at the exact number, one person's things in another's view.

Bugs found and fixed:

- The morning and weekly summaries, which go to the admin's phone or webhook, listed other people's tasks by title. They now cover only the admin's own.
- A damaged `memory.json` or `templates.json` was overwritten by the next save. It is now kept as `.bad`.
- When saving failed, a memory that was changed or deleted, an uploaded resource, or a program being installed stayed changed until the restart; the program said "being installed" and refused every later try.
- The overlap between passages of a resource was shown as 120 characters but was 0 unless it had been set by hand, and 0 could not be chosen.
- When indexing a resource again failed halfway, new vectors could be kept under the old model's name, so search compared unlike things. A resource also counted as ready before its index was saved.
- A headless saved task on a paid planner could have its request changed without the check that applies when it is made, and a saved task could be moved to a project its owner cannot use.
- Skill files with escaped quotes or a byte order mark in the front matter, and zip files made with backslashes, were read wrongly.
- Large whole numbers in an answer of an HTTP API lost their last digits, and a chat was not told when an answer had been cut off.
- `CMD.EXE /C npx` in upper case was not understood when setting up a program.

## Fourth round

The fourth round (December 2026) went through chats, projects and their conversation, tasks (planner, dispatch, fixer, agent mode, review), images, speech and 3D models, files, research and web search, spending, choosing a node, and the clients for Claude and OpenRouter. About 23,400 breaks were tried before the tests were written, of which 49% were noticed, and 23,700 after, of which 70% were. Chats went from 52% to 73%, projects from 49% to 70%, tasks from 46% to 66%, images, speech and 3D models from 40% to 67%, research and web search from 47% to 81%, spending and electricity from 58% to 84%, choosing a node from 44% to 77%, and the cloud clients from 49% to 83%.

- **Chats** (`chat_gaps_test.go`, `chat_parts_gaps_test.go`, `chat_switch_gaps_test.go`, `chat_versions_gaps_test.go`, `chat_run_gaps_test.go`): which model answers and what is unloaded for it, typed commands, attached documents, programs a chat runs, versions, reactions, limits.
- **Projects** (`projects_gaps_test.go`, `projects_chat_gaps_test.go`): deleting with and without the files, git and GitHub checks, suggested rules, sharing, threads and the coordinator.
- **Tasks** (`tasks_plan_gaps_test.go`, `tasks_dispatch_gaps_test.go`, `tasks_gaps_test.go`, `tasks_life_gaps_test.go`, `agent_gaps_test.go`, `task_files_gaps_test.go`): plans that are no plan, subtasks that fail or stall, fix rounds, review, risky commands, files outside the project.
- **Pictures, 3D models and files** (`images_gaps_test.go`, `node_sd_gaps_test.go`, `cad_gaps_test.go`, `files_gaps_test.go`): the line of waiting pictures, restarts, what is removed for space, installing stable-diffusion.cpp.
- **Research, comparing, electricity, spending, groups, hand-off, web pages, speech** (`research_gaps_test.go`, `misc_gaps_test.go`), **choosing a node** (`routing_gaps_test.go`), **try-outs and drafts** (`small_gaps_test.go`), **cloud clients** (`internal/llm/cloud_gaps_test.go`).

Bugs found and fixed. Privacy and access:

- In a chat, `/ ssh ...` with a space after the slash ran the command without marking its output as text from outside.
- The free search engine could be sent text of an attached document; it now gets only what the person typed. In research mode the same could happen when the plan was no use.
- Someone who may only use a shared project could change its instructions from a chat in it. That now takes *Can edit*.
- Sharing a project that could not be saved still counted until the restart.

Lost or cut without a word:

- Deleting a project with **Keep in archive** ignored a failed move and then deleted those files. Now all files are moved first, moved back when one fails, and nothing is deleted.
- `groups.json` was saved without the previous copy that loading expects, so a damaged file lost all sidebar groups.
- A rule that did not fit in full instructions was cut away; it is now refused with a message.
- The log of a failed GitHub check kept its start, not its end, where the error is.
- Several texts could be cut in the middle of a letter (search words, hand-off notes, commit and pull request titles, error texts).

Wrong choice or wrong text:

- The model picked by "chosen for" was used up by every answer, also one on a node chosen by hand.
- After a restart, making room for a chat's model ignored when the others were last used.
- Keeping a chat warm could load the wrong model on the node that answered last.
- The paid search helper could miss the newest question in a long chat.
- A program that ran into its time limit was reported as an unclear failure.
- A web page whose title ends like a document's file name was read as that kind of document.
- Old pictures removed for their age still counted toward the size limit, so too many were removed.
- Updating stable-diffusion.cpp left files of the old build behind.
- The Usage page mixed two months for local models when asked for a month that does not exist, and two notes about 3D models were wrong.

Known and not fixed: a damaged chat file is skipped without a message, and some limits given in characters count bytes. What the tests showed about planning and approving commands is handled with the task work.

## Fifth round

The fifth round (December 2026) went through the node code (jobs, commands, models, model servers, package caches, sleep, health) and through updates and rollbacks on both sides, with the installer. Before the tests were written, about 3,600 breaks in updates and 2,950 in the node code were tried; 46% and 45% were noticed. After, a random sample of 900 in each gave 56% and 48%: the new node tests are aimed at commands, upkeep and requests, and most of the start-up of model servers and the reading of hardware is as it was. Tests slower than 1.5 seconds were left out both times, so the real numbers are a little higher.

- **Installing, starting and rolling back** (`relaunch_gaps_test.go`): which copy starts, damaged and foreign programs, a rollback that fails half-way, a new version that keeps crashing.
- **Looking for and storing updates** (`update_checks_gaps_test.go`, `update_admin_gaps_test.go`): checksums, wrong platforms, branches, other forges, holds, who may do what, a source that is changed during a check.
- **Update everything** (`rollout_gaps_test.go`): the first node, what stops the rest, cancelling, a build that is replaced on the way.
- **Commands and upkeep of a node** (`node_commands_gaps_test.go`, `node_upkeep_gaps_test.go`): what each message from the controller does and answers, refusals, order, history, storage, sleep.
- **Requests to model servers and the package cache** (`node_requests_gaps_test.go`): every setting of a chat reaches the server, also when it is zero; what a command left in its cache is only kept when it is a plain file of a sane size.

Bugs found and fixed:

- When the update source (repository or branch) was changed while a check was running, the old check could still store its build, and automatic install could then take it. The same went for the programs kept for Add node and the list of suggested models.
- On Gitea and GitLab, a release named with a word, such as "nightly", counted as newer than every number, and stopped updates.
- A rollback that failed half-way left the newer copies set aside, so the next start ran an older version although the rollback had been refused. A failed rollback of a crashing version also ended its trial, so it was never tried again.
- A build of a branch with a hyphen in its name could not be held.

Three faults in the node code (a refused second update that ended the first one's guard, a job count read without the lock, a model deleted after a read error) were handed to the work on timing in nodes, which fixed them.

Known and not fixed: a power cut in the moment between setting copies aside and writing the pin leaves the newer copies set aside, and programs already stored stay stored when the update repository is changed.

## Sixth round

The sixth round (December 25, 2026) went through what was merged in the days before, about 33,000 breaks. All but about 90 of the 12,200 breaks in the code since the fifth round were tried: 61% were noticed before the tests were written, and 71% after. Of the older part a random sample of 2,500 was tried once: 64% were noticed. It also gave some tests; that part was not measured again. Tests slower than 6 seconds were left out when the breaks were tried first, and only the new tests ran the second time.

- **Accounts, money, settings** (`user_delete_gaps_test.go`, `tasks_replan_gaps_test.go`, `advisor_gaps_test.go`, `settings_form_gaps_test.go`, `claude_settings_gaps_test.go`): an account that could only be deleted in part stays switched off and can be deleted again, one account's deletion leaves the others, who may plan again with a paid planner or ask for paid advice.
- **Models on loan and nodes** (`task_loans_gaps_test.go`, `load_loan_gaps_test.go`, `placement_gaps_test.go`, `sleep_gaps_test.go`, `node_rest_gaps_test.go`, `gpu_yield_gaps_test.go`, `gpu_unused_gaps_test.go`, `gen_norun_gaps_test.go`): every step of a loan is on disk, how long a put-back waits, what keeps a node from being filled, waking, battery and heat.
- **Updates, pools, moving the controller** (`update_auto_gaps_test.go`, `rollout_rules_gaps_test.go`, `pool_build_gaps_test.go`, `pool_answers_gaps_test.go`, `controller_move_gaps_test.go`, `node_move_gaps_test.go`, `launcher_gaps_test.go`, `backup_restore_gaps_test.go`, `crash_report_gaps_test.go`, `node_link_events_gaps_test.go`, `job_records_gaps_test.go`): what proves a build, waves and their judge, the build a pool loads on, a crash report that cannot be put aside.
- **Chats, documents and pages** (`chat_notes_gaps_test.go`, `chat_opinion_gaps_test.go`, `chat_run_files_gaps_test.go`, `stash_chunk_gaps_test.go`, `web_page_gaps_test.go`, `web_answer_gaps_test.go`, `officelost_gaps_test.go`, `noleak_gaps_test.go`): what counts as a heading or a table, what a long page gives the model, what an edit of an Office file loses, logins that are hidden.
- **The rest** (`api_copies_gaps_test.go`, `model_memory_gaps_test.go`, `sample_week_gaps_test.go`, and `gguf_gaps_test.go`, `claude_models_gaps_test.go`, `power_gaps_test.go`, `names_gaps_test.go` in their packages).

One bug was found and handed to the work on the controller: a chat that read an Office file whose address or name has no extension got the bytes of the file instead of its text.

Still weak after this round: the start of model servers, the test of a pool on the node (`node_poolcheck.go`, whose own tests are slower than the limit, so the real number is better), an update of everything, and how a tool round of a chat ends. The seventh round took up all but the pool test.

## Seventh round

The seventh round (December 25, 2026) went back to three weak spots of the sixth: 3,513 breaks, tried with every test that takes less than 20 seconds, and what went unnoticed again with only the new tests.

| Part | Noticed before | After |
| --- | --- | --- |
| Tool rounds of a chat (`chat_tools.go`) | 64% | 75% |
| Updating every node (`rollout.go`, `rollout_pools.go`, `rollout_waves.go`) | 74% | 81% |
| Starting and stopping model servers (`node_llama.go`, its `_idle`, `_state` and `_util` files, `node_child.go`) | 62% | 74% |

- **Chat** (`chat_rounds_gaps_test.go`): how many tool rounds an answer gets, old messages that give way to the tools, a last answer that is only a tool call, a skill that brings its tool along.
- **Updates** (`rollout_steps_gaps_test.go`): the order of the first nodes, a slow download that is not given up, pools that need their time after the last helper, a node that cannot go back.
- **Model servers** (`node_llama_start_gaps_test.go`, `node_llama_around_gaps_test.go`): a load that is refused, a server that ends by itself and who reports it, chat caches in memory that must go with the server, copies over a bad link, the model that is back after a restart, the check that llama.cpp runs, idle unload.
- **Settings the node chooses itself** (`node_llama_placement_gaps_linux_test.go`, with a made-up graphics card): each is timed once, kept only when it is faster, and dropped by itself when the server does not start with it; a newer request ends a load at any of its tries.

Two small faults were found and handed on: a model server that ends at once without a word (a processor that lacks AVX2, for one) gives the person an empty reason, and a failed update of the only node says "Not updated: the other 0 nodes."

## Only the new code, only the new tests

`-since` breaks only the lines that differ from a commit or branch, and `-tests` tries what went unnoticed again with only the tests just added. In the sixth round the second try of 4,700 breaks took about 5 minutes that way.

## Not covered

What is still unnoticed is mostly texts, sort orders and limits that are off by one. The code that only runs on Windows and macOS was not broken at all, because the tool runs on Linux.
