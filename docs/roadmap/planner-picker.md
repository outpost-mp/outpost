---
title: Planner picker: a paid model for just the plan
status: Built (this PR); untested against the real Claude and OpenRouter APIs
size: M
release: 1.0
e2e: plannerpick.py, flow.py, edit.py, taskrewind.py, phonefit.py, robotfinds.py
---
The owner asked (2026-12-24) for a less clumsy way to pick local, Claude or OpenRouter for planning, above all "claude just for the initial plan".

- **One button in the message box** (`web/planner.js`) replaces the node box and the planner and Claude model boxes under Change options: nodes first, then paid models with a rough price, the rest behind **Show all…**. It shows in words what will happen ("Claude Opus 5.6 plans, then local").
- **Just the plan** (`planner_handover.go`, `Task.AfterPlan`): once the plan is approved, a node takes over before anything is written, so rewriting, reviews and fix rounds are not paid for. It is what a paid pick does; **Whole task** is the old behavior.
- **Plan card**: who made the plan, its cost, **Plan again with…** and, under Adjust, who takes over.
- **Claude and OpenRouter in a project's Ask**, for one message or the whole chat. Tasks such an answer starts are planned by that model and built by the nodes; threads it starts use the project's planner.
- Task mode now starts from the project's own planner; before, it always sent the cluster's default.

The nightly run of 2026-12-25 failed in `edit.py`, `taskrewind.py` and `flow.py` because of this change: with "just the plan" the stand-in llama-server now does the fix rounds, and it only knew how to ask a question. It now fixes as the Claude stub does. `edit.py` and `taskrewind.py` check that a node fixes, `flow.py` that Claude does when it was picked for the whole task.

Not done: a paid model in a chat outside a project; the prices of OpenRouter models in the menu.

Untested: the real Claude and OpenRouter APIs, the real cluster, real phones.
