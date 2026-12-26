---
title: Second read of the chat code, connectors, skills and documents
status: Built (this PR); untested on the real cluster
size: M
release: 1.0
manual: Each fix has a unit test that failed before it (mcp_client_answers_test.go, skills_again_test.go, docextract_cells_test.go, chat_list_lock_test.go, chat_versions_gaps_test.go).
---
The second part of the fresh read that [chat-read-again-first-fixes](chat-read-again-first-fixes.md) began.

- **Excel dates were numbers** (`docextract_cells.go`): a date came to the model as "45292". Dates and times in `.xlsx`, `.xlsb` and `.xls` are now read as such, also durations such as `[h]:mm` and the 1904 calendar of old Macs. Two versions of a workbook are still compared by their numbers.
- **CSV files with semicolons** (Excel writes them where the comma is the decimal sign) were cut at the decimal comma: "1,50" became two columns. The separator is now found from the first lines, and the model is told which one the file has, for its programs.
- **A connector whose server was restarted** failed every call until the controller was restarted too, when the server answers 400 to an unknown session (the official library's example does; the protocol says 404).
- **A file in a connector's answer was left out** as "non-text": GitHub's server gives a file's contents that way. Its text is read now, links are named, and an answer that is only structured data is shown.
- **A skill changed from a chat lost its other files** and the tools it may use. What the change does not mention is kept, and the card says so; a file sent empty is taken out.
- With more than 12 skills, the ones that match the message are now also found for messages in other alphabets.
- **One chat that was being saved could hold up all of them** on a slow disk: five places (such as moving a chat between projects and picking questions for a model try-out) kept the list of chats locked while they waited for it.
- **A branch of a chat whose files could not be copied** (a full disk) looked whole and had none of them. No branch is made then, and the reason is shown.

**Untested:** the real cluster, real connectors, `.xlsb` files from a real Excel (the test file is made after Microsoft's description).
