---
title: Planning a large project costs less
status: Built (this PR); untested with the real Claude and OpenRouter APIs
size: M
manual: Unit tests with a stand-in API cover it; what a real plan costs needs a paid key
---
The first real task on a large repository paid $0.71 for its plan, in three calls that each read the project again.

- **The index is chosen for the request** (`planindex.go`). It was every file in order of its name, cut off at a third of what the planner reads: 133,000 characters for a project of 3,500 files, without a single declaration, and 2,200 files (every folder late in the alphabet) were not in it at all. Now it is at most 48,000 characters: the files that share telling words with the request come first, with their matching declarations, then every folder with as many of its file names as fit. Third-party folders (`vendor`, `third_party` and so on) take one line, test files come last. A project whose whole index fits gets it as before. Checked against 71 past changes of this repository, with the commit message as the request: of the 396 source files they changed, the old index named 78% and showed declarations of none; the new one named about 92% and described more than half.
- **The planner may ask for files up to three times** (it was once, and a second request was thrown away as "not a plan" without a word). A path that ends in `/` gives the index of that folder. It is told what is not in the project, what it was shown already and when it cannot ask again.
- **What was sent stays as it was and is read from the cache.** Files the planner asks for go behind the prompt instead of into the middle of it, and the prompt is marked for Claude's prompt cache (`Request.CacheAt`, also for Claude models through OpenRouter). A node's llama-server need not read it again either. Writing to the cache costs a quarter more, so only what is likely to be sent again is marked: the index, and files after which the planner may ask for others.
- **The log says why an answer was not used**, for paid planners too, and how much of a call came from the cache.
- **Costs:** Haiku's higher price for prompts over 100,000 tokens now also counts for what is read from or written to the cache, and the pages that web searches bring in are counted. The caps go on assuming that nothing is in the cache, and since a follow-up PR they take two characters for a token (`CharsPerToken`, it was three): an index has little more than that, so a call could pass a cap by a few cents. Ordinary prose is now estimated too high, so a task pauses, or gets a shorter answer limit, slightly before its cap.

Left: a project of up to 200,000 characters is still pasted in whole for Claude.
