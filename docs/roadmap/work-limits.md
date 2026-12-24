---
title: How much work Outpost can take
status: Built (this PR); measured on a cloud machine with made-up data, simulated nodes and a stand-in model, untested on the real cluster
size: M
e2e: worklimits.py
---
Projects, documents, Artifacts folders, tasks, schedules and chats were each made bigger until something gave way, on a 4-core machine. What gave way first, and what changed:

| Pushed | Gave way first | Before | Now |
| --- | --- | --- | --- |
| Files in one project | The test run: every file went to the node in one message, which has a size and a time limit, and the node lost its connection. | 100,000 files (272 MB): tests could not run; 3.5 GB of memory | Tests run and pass; 0.6 GB |
| Files in one Artifacts folder | The disk: the whole index was written again after every file, and the first search after each file read all of it again. | 500 files: 33 s, 6.5 GB written, searches up to 0.6 s | 7 s, 0.14 GB written, searches under 0.05 s |
| Passages in one folder (limit 200,000) | Searching, which also waited for every save. | 0.56 s; 4.9 s after a new file | 0.05 s; 0.05 s |
| Rows in a spreadsheet | Over 64 MB of sheet data (about 500,000 rows) the file was read as empty. | "No text was found" | Read from its start, up to the usual text limit |
| Tasks at once | The controller's processor: each time a node came free, every waiting task measured its files on disk. | 1,000 tasks: not done after 6 minutes, 3 of 4 cores busy | Done in 4 minutes, a bit over 1 core |
| Deleting tasks at work | Each delete waited 2 s for nothing. | 300 tasks: 91 s | 16 s |
| A long chat on a small context (8,000 tokens) | The model's memory: instructions and tools filled the room for the conversation, so the model saw only the newest message, and nothing said so. | No earlier messages, no summary | A summary and the last few messages, or a note that they were left out |

Nothing gave way with 100 scheduled tasks in the same minute (all started within 2 s), a 3.9 GB upload, or 20,000 files in one upload.

- **Job inputs** (`job_pack.go`). Up to 8 MB of small files still travel in the job message. The rest are one compressed archive that the node fetches over HTTPS and unpacks into the job's workspace, where it is deleted again (feature `inputs.pack`). A node with an older version gets them one by one, the way big files already went.
- **Artifacts index** (`stash.go`, `stash_search.go`). While files are being indexed the index is written about one twentieth of the time, and always at the end; a file is *ready* only once it is on disk, so a restart never finds a file ready without its passages. New files are added to the word index and removed ones taken out of it, searches no longer wait for each other or for a save, and the vectors are compared on up to four cores. The files on disk are the same, so a rollback works.
- **Waiting in line** (`awaitTurn`, `fairline.go`). A call that is woken looks again only when nobody ahead of it wants all the nodes it wants. The order of the line is unchanged. A task remembers the sizes of its files between looks.
- **Long chats** (`fitStart`, `histRoom` in `chat.go`; `shortenHistory`, `summaryRequest` in `chat_summary.go`). In an answer with tools, which aims at half of the context, the conversation gets a third of that however long the system message is; the cut may not cost the last exchange; long earlier messages are shortened in the middle when fewer than five would fit; and the request for a summary is kept within the model's context, so it no longer fails when a long chat moves to a small model. On an 8,000-token context a summary is made about every second turn, which makes those answers slower on a slow node.
- **Uploads.** Too big an upload to a project's Artifacts (4 GB) or attachment to a task (50 MB) is refused before it is sent instead of after. Two to four documents are read at a time. An office file whose text part unpacks to more than 64 MB is read from its start and says so.

Left alone: one person's tasks take turns call by call, so many tasks started together also finish together. A task on a project of 100,000 files spends 5 to 7 s between steps listing them. The planner's first request on a big project was unlimited too; that is fixed in the work on project tasks.

Untested: the real cluster, Windows and macOS nodes unpacking the archive, a slow disk or a small board, and real embedding models at these sizes. The long chat was tried with a real llama-server and Qwen2.5 0.5B.

Tests: `testing/e2e/worklimits.py` (nightly), `cmd/outpost/work_limits_test.go`, `job_pack_test.go`, `docextract_big_test.go`, `chat_summary_test.go`, and `perf_work_test.go` (`sh testing/run_all.sh perf`).
