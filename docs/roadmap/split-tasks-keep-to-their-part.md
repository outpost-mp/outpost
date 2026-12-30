---
title: Split tasks keep to their own part
status: Built (this PR); untested with real models and on the real cluster
size: S
release: 1.0
manual: Unit tests with stub planners (cmd/outpost/project_owner_words_test.go, project_say_start_test.go); whether a real model keeps to its part needs a model
---
From a test of the project chat on the main cluster (build 786):

- **A message split over several threads** ("two tasks please: …") gave two tasks that each planned both changes, since
  the planner is shown the owner's whole message. A thread's planner is now told to do only its part, and that the words
  are there for limits and exact names. What they say must not change still holds.
- **A claimed start with only the example as its block** is now asked once more, like a claim with no block.
- **A token without "May approve held plans"** that approves a plan waiting for the owner's answer is told that reason,
  not that outside text was involved.
- **A delete the owner's message names** is no longer called unasked for when the sentence also holds a "don't" or the
  message was sent by a program. The second says that a program asked for it. Every plan that deletes still waits.
