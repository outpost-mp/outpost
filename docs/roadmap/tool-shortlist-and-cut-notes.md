---
title: Tool shortlist and cut-result notes
status: Built (this PR); untested with real local models and real connectors
size: S
release: 1.0
manual: Prompt behaviour with real local models and third-party MCP servers cannot be checked on the build machine; unit tests cover the shortlist, the all_tools escape and the cut notes.
---
Survey ideas 3 and 9. With more than 12 connector tools on, a chat answer offers only the 8 that match the newest message (word match on name and description) plus `all_tools`, which lists every tool and offers all of them from the next step (`shortlist` in `connectors.go`, loop change in `chatWithToolset`). No match or no message signal means all tools, as before. Cut tool results (web pages, web search, run_code, connectors, cluster tools, project files) now end with a note of what is shown and how to ask for the rest: line range and `start_line` for project files, `start` for `read_page` (`clipLines`, `cutNote`, `clipTool`, `clipPage`). Not run against the lab prompt baselines.
