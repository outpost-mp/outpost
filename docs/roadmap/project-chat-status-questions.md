---
title: The project chat answers what the threads are doing, at once
status: Built; tested with a stub model, untested on the real cluster
size: S
release: 1.0
e2e: statuspost.py
---
The project chat starts threads and hears back from them, but "What are the threads doing?" was put to its model. On a cluster where the threads keep the nodes busy that took minutes, and the model only knew "working", not on what.

- **Answered without a model** (`statusAtOnce`, `project_status_ask.go`): a short, plain question about the threads or tasks gets the list of Outpost's status posts, written from the threads' and tasks' own state: needs you, failed, still working, done in the last day. "How is the parser review going?" shows that thread and its tasks. Also with a paid planner (no call, no cost). "How is it going?" counts only while something is working.
- **A working thread says what it is at**: waiting for a node and how many are ahead, or for how long it has been answering and the last file or page it looked at. The model is told the same (`projectThreadsState`), and how far a running task is.
- **"Stop the parser thread"** stops that thread's answer when exactly one thread fits the name. The project chat could not stop a thread before.
- The wordings are narrow and English only; the rest goes to the model as before. None of the 79 scored messages about threads (`testing/decision_probe/followups.json`) that belong to a thread or start work is taken for such a question (`TestStatusAskLeavesRoutingAlone`), so starting threads is unchanged.

**Untested:** the real cluster; other languages.
