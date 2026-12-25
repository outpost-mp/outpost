---
title: Project chat, thirteen faults found by reading it
status: Built; tested with a stub model, untested on the real cluster
size: S
release: 1.0
e2e: projmenu.py, statuspost.py, gone.py
---
Found by a reading of the whole controller on 2026-12-25. Tests: `project_chat_read_test.go`.

- **A follow-up to a busy thread waits up to 2 hours**, as Outpost's own messages do; it was given up after 6 minutes although one answer may take 35. It waits in memory, so a controller restart still loses it. Several waiting messages arrive in the order they were sent.
- **Web text in a thread's latest answer no longer gets into every prompt of the project chat unmarked.** The list of threads says that there is such an answer and that read_thread shows it (threads can use read_thread now too); reading it marks what is written next. The answers of the two requests after it count as well, since they may repeat it. In a project cloned from git every answer that read a file counts as outside text, so there the list shows few answers. Marking the whole list instead would have held every plan for approval for as long as that thread is listed. A model without tools that is given a thread's transcript is marked too.
- **A project research report is marked as text from outside**, also when no "Research finished" message follows it. When it cannot be saved to Artifacts it stays in the conversation, with a note; it used to be hidden behind the error.
- **The status post sees a thread's task that waits for the owner** (it said "Nothing needs you right now"). A thread whose last answer failed is listed as failed, not as an empty question.
- **Clear project chat removes everything the messages left**: pictures, documents, the second copy, the summary, the search index, kept calls and job records, the cache key.
- Stopping a thread is not reported to the project chat as a failure. "How is the project going?" is not taken for a question about the only thread. A task started with the Task choice while an answer is written does not change what that answer is judged by. An action block without its closing tag counts right below a quote or code block. `list_artifacts` accepts the folder name "Artifacts". `read_page` in a project conversation looks for the part of a long page that fits the question.

**Left:** the list of tasks in the same prompt shows the first 300 characters of a task's result, also when the task read the web.

**Untested:** the real cluster; whether local models call read_thread for an answer that the list leaves out.
