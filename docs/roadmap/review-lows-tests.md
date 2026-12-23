---
title: Small review findings in the guard tests
status: Built (this PR)
size: M
manual: None needed; these are the tests themselves
---
The Low findings of the December 2026 line-by-line review about tests that could not fail, looked at less than they said, or could fail for the wrong reason (GA-3 to GA-8, GB-3 to GB-9, GB-11, GB-12, GC-4 to GC-10, GD-6 to GD-12, GE-4 to GE-16).

- **Guards that read the code** now see more of it: lock order (goroutines, deferred calls, package locks, every platform's version of a function), request body caps (any name, all packages), outside connections and network programs, web search text, operations that are marked before they are waited for, and the quiet environment of model programs.
- **Sign-in:** routes outside `/api/` are walked too, with a list of the ones that are public on purpose.
- **Words and colors:** the American spelling rule covers capital letters and text that comes from the controller, which fixed four model notes and one label. The contrast check covers all five accent colors, light and dark.
- **Checks that asserted nothing** now assert: a tampered copy names the node that sent it, a redirect to an internal address is refused after the first hop, preferences are read back from disk, an idle page is sent nothing.
- **Timing:** fixed sleeps were replaced by waiting for the thing itself, stand-in nodes and loops end with their test, and a wait that would hang now fails by name.
- **Browser and lab scripts:** the connector script checks the header it saved is sent, notifications check their topic, uploads are checked by the model's own name, and phone fit no longer skips a part it cannot find. A browser script that hangs is stopped after 45 minutes. Lab stages that change a cluster run only when started by hand. Script headers no longer promise checks the scripts do not make.
