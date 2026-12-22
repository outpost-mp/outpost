---
title: Review fixes, batch G (tasks, chat, projects, knowledge, backup)
status: Built (this PR); untested on the real cluster, real Windows and real Macs
size: M
manual: Unit tests cover each fix (one test or more per id, named in the commit); nothing here has a lab check or an e2e script. PJ-5 was not run against a real ssh, macOS or Windows.
---
Fixes from the line-by-line review of 2026-12-21, one commit per finding.

- **AU-2**: the 4-hour limit of an unattended task counts from when the current run began (`runStarted`, set by `startTask` and at the end of a cost-cap pause), not from when the task was made, so a follow-up, resume or re-run on an older task is no longer stopped at the next minute tick (`unattended.go`).
- **AU-4**: a config import leaves every setting the table marks "keep" alone; `chat_recall`, `skills_off`, `connector_oauth`, `setup_wizard` and `model_shares` used to be taken from the file (`config_export.go`).
- **AU-5**: a backup download that fails partway cuts the connection, so the browser shows a failed download instead of a whole-looking file that cannot be restored; a file that vanishes during the backup is skipped instead of failing it (`backup.go`, `internal/store/backup.go`).
- **TK-3**: a task that waited at a cap, was interrupted by a controller restart and is then resumed goes back to the right step (planning when it has no plan or the person had replied to an unapproved plan), not to running (`resumeFromLocked` in `tasks_http.go`).
- **TK-4**: Stop while the tests wait for the automatic tool install leaves the task cancelled; it used to go on and finish as done (`tasks_fix.go`).
- **TK-5**: best-of-N matches the judge's letter to the version's label, so a pool with a gap after the syntax check (B and C) no longer writes C for "PICK B" (`bestofn.go`).
- **TK-6**: Download .zip and share links make a fresh zip when any file is newer than the saved `result.zip` (after Undo, a rewind, a picked version, or another task in the project) (`tasks_http.go`).
- **TK-9**: a paid call made for a task that has already ended (the project rule suggestion) is refused at a cap instead of turning the finished task into a paused one nothing can wake; the suggestion also checks the monthly cap first (`tasks_calls.go`, `project_suggest.go`).
- **TK-10**: Re-run plan after a file was saved by hand puts back every round down to the one the plan ran in, so the plan no longer runs on top of its own earlier output; the note says the hand edits were undone too (`tasks_rerun.go`).
- **CH-2**: Regenerate followed by a controller restart keeps the old answer and its versions: they are saved on the chat while the new answer is on its way and put on the restart note (`PendingAlts` in `chat.go`).
- **CH-3**: the chat summary starts where the answer's own path cuts the history; answers with tools keep half the context for tool results and used to lose their oldest turns without a summary (`chat.go`, `chat_summary.go`).
- **CH-4 (part)**: after a node drops out, an answer that had already done something the person allowed (a card answered yes, Always allow, a connector tool not marked read-only) is not answered again on its own, and the error says why (`actedFlag` in `chat.go`). Still open: the paid search brief is looked up again on a retry and `run_code` programs run again.
- **CH-5**: Branch keeps the project, the Agent mark and the connectors, so a branch of a project conversation can be sent to and a branch of a coding tool's chat still gets no tools (`chat_versions.go`).
- **CH-6, D1-5**: a new chat sent as a command with an attachment and no text is refused with 400; it used to panic and leave an empty chat in memory (`chat.go`).
- **KN-3**: the 100-fact memory limit is each person's own, not shared by all accounts (`memory.go`).
- **KN-4**: a stash change refused because indexing runs (409) changes nothing; the name and passage size used to be set first (`stash_http.go`).
- **KN-5**: a resource whose index run fails keeps the passages it had, in memory as on disk (`stash.go`).
- **PJ-3**: a refused project settings request changes nothing (the bad branch name used to stay in memory and reach `project.json` with the next save); an empty branch name on a git project keeps the branch it has (`projects.go`).
- **PJ-4**: moving a project's own chat out of the project makes the project forget it, so the next message starts a new project chat; a thread, and a chat that has threads, cannot change project (`handleChatMeta` in `groups.go`).
- **PJ-5**: the ssh line git runs through a shell quotes the known_hosts and key paths and gives them with forward slashes, so SSH remotes work when the data folder has a space (the macOS default) or backslashes (`gitEnv` in `projects_git.go`).
- **D3-2**: an answer cut off by a planned restart is waited for when the chat has an image or is set to a model by name too: the check on the node goes by the model that is loading back while the heartbeat shows none (`chatNodeModel` in `chat.go`).
