---
title: Four small gaps in the command sandbox
status: Built (this PR); untested on the real cluster
size: S
manual: Unit tests in internal/sandbox cover each; a kernel without Landlock was not at hand
---
Found by reading the code. A stopped command's own programs get the same 3 seconds to finish as without the sandbox, also when the shell that started them has ended (`waitForGroup`). A node that has run out of open files asks again a minute later what its sandbox can do, instead of remembering "nothing" until it restarts. Shared memory whose name carries the number of a program that ran before the command and still does is another program's and stays (`ownerRuns`). The note that a fixer gets after a failed command no longer promises a file limit on a machine that has neither Landlock nor user namespaces. Basic mode still runs commands there, and the Nodes page shows it as "Partly".
