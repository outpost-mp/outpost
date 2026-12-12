---
title: Run code gets the uploaded files themselves
status: Built (this PR); untested on the real cluster
size: S
release: 1.5
checks: live.edit-csv, live.edit-docx, live.edit-xlsx, live.code-network
---
Before, Run code saw only the text Outpost read from a chat's documents: a CSV arrived tab-separated and a Word or Excel file only as `files/<name>.txt`, so an "edit this file" request rebuilt the file from text. Now the controller keeps each uploaded document as it was sent (`chats/<id>-docs/<msg>-N.orig`, up to 8 MB a file, not for documents fetched from a link) and Run code gets it as `files/<name>`, plus `files/<name>.txt` with the read text for files other than CSV and plain text (`chat_docs.go`, `chat_run.go`). The original is deleted with the chat and copied by Branch. Found by the live lab run of 2026-12-12 (edit-csv failed). Chats from before this change keep the text-only behaviour.

Same PR: a model that copies an earlier answer's run summary ("[Code run for this answer: ...]") instead of calling run_code is told once that nothing ran and asked to call the tool; a copied block is removed from the shown answer (`chatWithToolset` in `chat_tools.go`, `stripFakeRunSummary` in `chat_run.go`). Found by `live.code-network` on 2026-12-12.
