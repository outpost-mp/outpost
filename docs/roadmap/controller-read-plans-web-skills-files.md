---
title: "Whole controller read for bugs: plans, web look-ups, skills, pictures and model files"
status: Built (this PR); untested on the real cluster
size: L
manual: Most need two things to happen at one moment (a stop during a wait, a file changed by another task, a closed page); unit tests build those (the tests beside each file named here).
---
The third set of fixes from reading all controller code on 2026-12-25 ([the first](controller-read-updates-and-placement.md), [the second](controller-read-tasks-models-accounts-chats.md)). Two fresh reviews of the changes found nine more faults, one of them serious (files hidden by `.outpostignore` could reach a planner through a plan that renamed their folder); all are fixed, see the last section.

## Plans and tasks

- **, the rest. Picking another version of a best-of subtask overwrote other tasks' work.** It wrote the project's files while another task worked on them, or after a later task had changed them. Now it answers 409 and changes nothing in both cases, as Undo does. `holdForPick` in `tasks_putback.go`, `handleBestOfPick` in `bestofn_compare.go`.
- **A large project's plan was made without the linked pages, documents and memory.** When the planner asked for files, the second prompt had only the files. Now it has all of them. `planTask` in `tasks_plan.go`.
- **After a Rewind, "Re-run plan" ran the plan that was taken back.** Now the task gets back the plan the thread still shows; subtasks whose files are there count as done, the others as not written. A plan that was only proposed does not count as approved. "Rewind files only" changes nothing here. `planAsOf`, `takePlanLocked` in `tasks_rewind.go`.
- **"Try again" after a failed change to a plan offered the old plan.** Now the planner is asked for the change again. `resumeFromLocked`, `changeAskedLocked` in `tasks_http.go`.
- **Rust tests were never run.** A crate with its tests in the source files was called "no automated tests". Now `cargo test` always runs. Test files of C, C++ and Kotlin are recognised too. `noTestsToRun`, `isTestFilePath` in `tasks_scope.go`.
- **An edited opening request lost "Tests first" and the project's test command.** Now it is planned as a first request again. `firstRequestLocked` in `tasks_chat.go`, also used by `planTask`.
- **"Try again" after an edit by hand planned "You edited 1 file by hand".** Now the request itself, with its pictures, is asked again as a new round. `carryRequestLocked` in `tasks_http.go`.
- **Giving planning to a node at the cap sent it a prompt far too big.** Now the prompt is made again for the new planner. `errPlannerSwitched` in `tasks_calls.go`, `planTask`.
- Saving a file by hand now takes its turn with the task's other actions (`taskAct`, one line in `controller.go`). No test of its own.
- **A pull request review did not say that it covered only part of the diff.** Now `cut` is true whenever the model saw only part. `prReviewPrompt`, `handlePRReview` in `pr_review.go`.
- **A scheduled run could go on to a paid planner or to a task that waits for a person.** Now a next step with a paid planner does not start after an unattended run (history and notification say why). A next step that is not Headless makes its plan and waits for its owner, who gets the usual "plan ready" notification. A chain started by a person works as before. Headless can no longer be ticked or unticked so that a headless saved task is followed by one that is not. `chainNext`, `headlessChainLocked` in `chains.go`, `handleEditTemplate` in `templates.go`.
- **A run stopped at the 4-hour limit failed without a word.** Now it ends like any failure: reason in the thread, notification, "always" next step and `task_failed` triggers. `stopOverlongUnattended` in `unattended.go`.
- **A plan that deletes or renames a folder failed every time.** Now the folder's files go one by one, so Undo brings them back. A file in it that a subtask writes stays. Refused while planning: the whole project, a folder moved into itself, over 500 files, a folder with files hidden by `.outpostignore`, a hidden file renamed to a path that is not hidden, and anything in `.git` or `.outpostignore` itself. `expandFileOps`, `applyFileOps` in `fileops.go`.
- **Best of N dropped right ES modules on a node with an older Node.js.** Now each .js file with `import` or `export` lines is checked as an ES module. `checkFiles` in `bestofn.go`.
- **The public share page showed the cost.** Now it is left out, also for results saved earlier. `shareMessages` in `taskshare.go`.
- **A saved task over 64 KB could not be edited.** Saving and editing now have the same limit, 1 MB. `handleEditTemplate` in `templates.go`.
- **"Tests first" took inspector.py or latest.js for a test file.** Now "test" or "spec" must be a word of the name. `looksLikeTestFile` in `tasks_testfirst.go`.
- **A project card counted links as files.** Now it matches the file list. `countRepoFiles` in `repocount.go`.

## Web look-ups and .outpostignore

- **Addresses with parentheses were cut.** An address such as https://en.wikipedia.org/wiki/Mercury_(planet) was cut at the ")": a research report lost its source, a good address was called made up, a pasted link opened another page or was refused. Now parentheses that open and close inside an address belong to it, and those around it do not. One shared pattern: `urlParens`, `urlRest` in `weblookup.go`, used by `pageURLRe`, `bareHostRe` (`chat_tools.go`) and `researchURLRe` (`research.go`). A footnote number written directly after an address no longer sticks to it (`findings` in `research_sources.go`).
- **Old chats were never indexed again after the embedding model changed.** Search in past chats went by words only, for ever, for chats nobody wrote in. Now they are indexed with the new model; without any embedding model the stored vectors stay. `recallIndexPass` in `recall_index.go`.
- **Stop while links were read marked the links as broken.** For 10 minutes every new plan was made without the pages. Now a stopped look-up is not remembered, and a link that failed is tried again after 30 seconds instead of 10 minutes. `webContext` in `weblookup.go`.
- **After a search, read_page gave only the first 1 MB of a page as if it were all.** Now it reads the page again with the 4 MB limit, and a page cut at either limit says that it goes on. If the second read fails, the first part is used, with that note. `fetchWebPageMax` in `web_page.go`, `runChatTool` in `chat_tools.go`; pasted links get "[…cut]" (`fetchPageText`).
- **`**/secrets/*.env` in .outpostignore hid only the top folder.** Files in deeper folders went into planner prompts, also to a cloud planner. Now a leading or middle `**/` stands for any number of folders, as in git. Four smaller gaps that also showed files git would hide are closed: `/**`, `[!a]`, a first line after a byte order mark, and `a/**` followed by `!a/`. `add`, `ignored`, `matchParts`, `globMatch` in `codeindex.go`; `docs/using-tasks.md`.
- **A search about reCAPTCHA was taken for a robot check.** DuckDuckGo was then skipped for 10 minutes for everyone. Now a page with results on it is never a robot check. `ddgSearch` in `websearch.go`.
- **"Save to project" took the executable bit off a script.** Now the file keeps its mode. `handleProjectSaveFile` in `preview.go`.

## Agent, skills, SSH, 3D models and pictures

- **An agent's cut results.** An agent (fix round, investigation) that read a big file was told that the file ended where the cut was, and lost the last lines of a long command output, where the verdict is. The loop cut the results of `read_file` and `run` a second time. Those two cut their own text, and the loop now leaves them alone (`agentRun.loop`, agent.go).
- **Waiting for "Run it".** In a project that asks before commands, the time until the person answered counted toward the agent's 20 (or 8) minutes. The wait is now measured where the question is asked and is free for every tool (`agentRun.ask`, `loop`, agent.go).
- **A fix made before the tool calls broke off.** The round said "did not propose a fix" and did not run the tests again although a file had been changed. What the agent wrote now counts as part of the round (`agentFix`, agent.go; `fixOnce`, tasks_fix.go; also used by the CI fix).
- **History of a shared skill.** Everyone could read the older versions of a shared skill (Files tab, `?v=`, download) and saw the title of the private chat it was made in. Everybody but the owner now gets the current version only, with "made in chat" and no title, old skill name or version number (`skillAs`, used by `skillFor` and `skillsFor`, skills.go). Every reader goes through these two: list, get, download, duplicate, restore (owner only), `use_skill`, `read_skill_file`, Run code files, a picked skill, the outside mark. Remaining direct uses of the store: ownership, saving, deleting, sharing.
- **Typed answer to "Run this command?"** The words were dropped. The command is still skipped, and the agent now reads "The person said: ..." (`mayRun`, agent_risk.go; `run` and `noteCall`, agent.go).
- **Two skills of one name.** Picking a shared skill with the name of one of your own put your own skill's files into Run code. Loaded skills are now kept by id, and a loaded one wins for its name (`skillTools.find`, `runFiles`, `unlock`, skills_chat.go).
- **SSH Test and Read host key.** Closing the page saved "canceled" as the server's error, and removing the server meanwhile crashed the request. The work now goes on without the page, and a removed server gives 404 (ssh_servers.go). Same faults fixed in the web APIs' Add, Check and Test (http_apis.go).
- **Style notes** are counted in characters, not bytes (`houseStylePrompt`, skills_background.go).
- The guide now says that sharing ends when the admin becomes a plain user, and that others see the current version only (docs/chat-and-api.md).
- **Load from chat.** `/load m` used the context, draft model and layers of the model loaded there before, or was refused because of them. Saved settings are now used only for the same model (`loadBody`, cluster_tools.go; docs/chat-and-api.md).
- **Task from an answer that read outside text.** A plain chat's `start_task` now marks the task as held, as the project chat does; a typed /start does not (`clusterTools.exec`, cluster_tools.go).
- **"Ask for changes" without a file.** The change was ignored and the first description sent again. It is now part of the request, also for the web look-up (`runCad`, cad.go).
- **A good 3D model marked failed.** When a correction cannot be rendered, is too big or has nothing solid in it, the last good model is kept and the run is done (`runCad`, cad.go).
- **An OK taken for a file.** A sentence with a semicolon and brackets no longer counts as OpenSCAD (`cadExtract`, `cadSaysOK`, cad.go).
- **4,000 characters** are characters for 3D models, changes and pictures, and a change that is too long says so (cad.go, imggen.go).
- **A write that never left.** A refused certificate or a connection that did not come about is told and logged as "not sent" (`apiHops.reached`, `apiDo`, http_apis.go).
- **A new API token** clears the old one's error; the same for a new SSH password, which also clears its test date (`handleEditAPI`, http_apis.go; `handleEditSSH`, ssh_servers.go).
- **Refused picture (owner's cluster).** The message named one node only. It now names each: "no node can run Z-Image Turbo (Q4) at 512x512 right now. Paused: desk, server. Offline: gaming. Not enough memory for it: old. The picture program does not run there: pi." (`whyNoNode`, gen_norun.go; at most 6 names per reason). A laptop says "Paused while on battery". The chat tool `make_image` gives the same reasons instead of "download an image model" when a node has one (`readyImageModel`, skills_chat.go).
- **Seen, not counted: "(not saved)"** on the chip of a declined SSH command or API request is gone; it stays for save_skill (`askNoAlways`, skills_chat.go).

## Model files and pools

- Every split model whose files the controller holds showed a File warning for each part after the first ("names no model architecture"). Only the first part has that data, so the later ones are no longer warned about. All models are checked again once. (`Check`, `CheckRules` in `internal/gguf/check.go`)
- A network folder that was removed and added again left its models on "Folder offline" for good. The controller now remembers a removed folder while the library has models in it, and gives it the same identity when the same path is added. (`handleShares` in `model_share.go`, `ModelSharesGone` in `controller_settings.go`)
- A folder listing that failed in the middle of a scan (the NAS went away, one folder unreadable) turned its models "failed" until each was checked by hand. When the root cannot be listed, the folder now shows an error and its models are offline until it answers. Models below another unreadable folder stay as they are; the rest of the network folder is still judged. (`scanShareTree`, `applyShareState` in `model_share.go`)
- With "Add new models" on, a model removed from the library was back at the next scan. It now stays out, and is still listed under Found on a disk. It comes back when added there, when the option is switched off and on, or when its file leaves the folder and returns. (`skipShareModelLocked`, `autoAddShares` in `model_share.go`, `handleDeleteModel` in `controller_models.go`)
- After a model's file was replaced, memory and speed estimates and sampler settings still came from the old file. The new file's header is read now. (`filesChange` in `model_other_copy.go`)
- A loose vision projector in the models folder was offered as a model of its own. It is left out, also when a node reports one. (`looseModels` in `model_found.go`)
- "Load on N nodes it fits" counted nodes with an attached model server, which refuse every load. (`nodeFitsLocked` in `model_fit.go`)
- **A failed pool took down a working model.** A pool that had failed to load took down another model that worked on its main node, at every restart of a node and at every retry. While another model answers there, or is starting, the pool is now left alone. It is tried once more when something changed since its last failure: the Outpost version of its nodes, the llama.cpp build, a setting that matters for loading, or a node that was restarted or away (the last only once until one of the others changes). During an update of the nodes it waits until the update has ended. The failure is saved, so a restarted controller knows it too. A load by a person always goes ahead, and with nothing else running the pool is retried as before. (`poolGave`, `poolRestsLocked`, `poolMayWorkLocked`, `poolTried` in `pool_retry.go`, `poolKeeperPass` in `controller_models_pool.go`)
- **"Passed the check" for a pool that never loaded.** The result of an update said that a node "passed the check" although its pool had not loaded. It now adds "Not checked: the pooled model on X, which did not load before the update either." When another model answers in the pool's place, that model gets the test call, and the update does not wait for the pool. (`poolsUnchecked`, `poolSettledLocked` in `rollout_pools.go`, `runRollout` in `rollout.go`)

## Repairs after the review

- **Hidden files came out through a plan.** A plan that renamed a folder with files hidden by `.outpostignore` gave them paths that no rule matches, and one that deleted such a folder put their text into the next prompts, those of a paid planner included. Now such a folder is refused, while planning and again when the plan runs; the error names the folder, not the file. A hidden file cannot be renamed to a path that is not hidden, and the text of a deleted hidden file is in no worker's or reviewer's prompt. A plan cannot delete or rename `.outpostignore` itself. (`expandFileOps`, `fileOpAllowed` in `fileops.go`, `deletedText` in `tasks_dispatch.go`)
- **A plan could delete or rename Git's own files.** Now `.git` in every spelling, and the project's top folder ("." or "src/.."), are refused in delete and on both sides of a rename. (`fileOpAllowed`, `validateFileOps`, `expandFileOps`)
- **A second try deleted what the first had moved.** With "rename a to old/a, delete old", a try cut off after the rename deleted the moved files when it ran again. Now what is under a rename's new path stays. A plan that deletes "old/" and renames something to "old" is refused with the slash too, as it was without. (`expandFileOps`, `validateFileOps`)
- **A next step approved its own plan after an unattended run.** Now only its own Headless mark does that. Without it the plan waits, and the owner gets the "plan ready" notification. A paid planner is still refused after an unattended run, with the line in the history and a notification. (`chainFrom` in `chains.go`, `createOpts.NoPaid` in `tasks_http.go`)
- **Many deleted files pushed the failure out of the fix prompt.** Now at most 20 names are listed, and how many more there are. (`testAndFix` in `tasks_fix.go`)
- **A fix was forgotten when the request after it failed.** The agent had changed files, its tool calls broke off, and the single request after it failed: the task failed, or tried again as if nothing had changed. Now the changes are tested as that round's fix. A cancelled round still ends. (`fixOnce` in `tasks_fix.go`)
- **"No room for the new one" when there was.** Replacing another file under a model's name was refused although the node would have deleted chat caches to make room, or had more free than it said when it connected. Now both count, for the disk and for the storage limit. A node that is already over its limit is judged by how far it is over; before, it counted as exactly at the limit. (`roomForOtherLocked` in `model_other_copy.go`)
- **A change during a pool's try counted as tried.** A node restarted, or a setting changed, while a pool was loading: when the load failed, the pool was not tried again with it while another model answered. Now the state from when the try began is kept, for the pool keeper and for a load by hand. A node that dropped out during the try and comes back is still a reason to try again. (`poolTried` in `pool_retry.go`, `poolKeeperPass`, `handleLoadModel`)
- **A removed model came back from its second copy.** In a network folder with "Add new models" on, another copy under the same name took its place at the next scan. Now the other copies in that folder are left out too; they stay under "Found on a disk". (`skipShareModelLocked`, `shareCopies` in `model_share.go`)

## Also fixed

- **A chat set to an offline node said that no node has a model.** It now names the node and says whether it is offline, paused, on battery, too hot, removed or without a model. `pickedNodeAway` in `chat.go`.

## Found and left

- ES module check: sending the project's package.json was not chosen. It does not help where there is none, such as plain web pages, or where a bundler project has no `"type"`. Checked with Node.js 22 made as strict as 18, not with a real 18. JSX in a .js file still fails the check for every copy; then the judge decides.
- When the planner's node is removed from the cluster in the middle of planning and a smaller node takes over, the prompt keeps the old size. Read, not reproduced.
- After a Rewind the task's status, error and test result are still those of the last run.
- Folders inside a renamed or deleted folder that hold only links stay. An edited plan is checked for these folder limits only when it runs. The planner's instructions still say "files" only.
- `cargo test` in a crate without any tests now ends as "the tests pass" (it did compile).
- `docs/**` still hides every folder named `docs`, where git hides only the top one. Changing it would show files that are hidden today. The docs now say so.
- `.outpostignore` hides more than git in a few other cases (`docs/**` then `!docs/keep.md` keeps the file hidden). Left: it errs on the hiding side.
- **Some "!" lines show more than git, as before:** `!a/**` also shows a folder or file named `a` itself, so `a` then `!a/**` shows the contents of `a`, which git keeps hidden. `![!a]` is read as "! or a". Left because hiding them would take files away from people who wrote the line to see them.
- `argKey` (`cluster_tools.go`) still refuses any address with parentheses as "known" in a connector call. That is a safety rule and errs on asking.
- A DuckDuckGo page with no results at all for a question that holds "g-recaptcha" is still taken for a robot check.
- `genFit` and `--offload-to-cpu`: not provable without the program or a GPU. Left.
- `findReadyModel` / `listReadyModels` race: no writer found, so no proof. Left.
- "Outside its hours" and "a game has the card" are not in the refusal because they never cause one: pictures do not look at working hours at all (genNodesFramesLocked), and a node with a game accepts the picture, which then waits.
- A folder that was removed and added again before this version stays broken; its models must be removed and added once. Matching old records by file and size was left out.
- Models that an earlier version marked failed this way still need Check again once.
- After the one new try fails, the other model is not put back; the node loads it again only at its next restart. Until then the pool is retried as before.
- On the node: no fault in the reload. The node keeps the last load that took effect as the one to restore, so a failed pooled load leaves the earlier model there (`loadAsked` in `node.go`, `autoload` in `node_llama_util.go`). Going back to that model at once after a failed pooled load would close the gap above.
- Agent mode's own tools (`read_file`, `list_files`, `search` in `agent.go`) do not check `.outpostignore`, for files that are there or deleted. A subtask may also write a new `.outpostignore`. Both are older than this work.
- `node_modules` always counts as hidden, so a folder with one in it cannot be deleted as a whole.
- When the folder a rename goes to already has other files, they stay also on the first try, although the plan deletes the folder around it.
- When the agent itself ends with another error (its node went away) after it changed files, the round is still tried again without a word about those changes. Counting it would use up a fix round and skip the wait for the node.
- The very first load of a cluster also settles on a llama.cpp build. If that pool fails, this counts as a change, once.
- A copy in another network folder with "Add new models" on still comes in, and so does one in a folder that could not be read when the model was removed.

**Untested:** the real cluster, Windows, macOS, real network folders, real GitHub.

