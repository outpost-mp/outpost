---
title: Close read of connectors, SSH servers, HTTP APIs, notifications and the config file
status: Built (this PR); untested on the real cluster
size: M
release: 1.0
manual: Each fix has a unit test that failed before it (read_again_connectors_test.go).
---
The code for connectors (web addresses and programs), their sign-in, SSH servers, HTTP APIs, notifications, triggers and the config file was read line by line with real services in mind. Fixed:

- **Notifications:** an ntfy or webhook address that redirects (`http://` typed for a server on `https://`) got an empty GET, and the message counted as sent, also by *Send test*. A failure with a long error never reached Discord, which refuses more than 2,000 characters.
- **SSH servers:** a server that takes the password only as a question (FreeBSD, PAM with `PasswordAuthentication no`) was reported as "refused the password" without being given it. Users of a domain could not be typed in.
- **HTTP APIs:** a log or file sent as `application/octet-stream`, in an older encoding or with one odd byte was called binary and not shown. `tail_lines` of a log over 4 MB gave the end of its first 4 MB. *Test* called an API wrong because it has nothing at its bare address.
- **Long ids:** numbers of more than 16 digits lost their last digits on the way to a connector or an API.
- **Connectors:** a request of the server's own that has the same small id as ours was taken for the answer. Too large, too slow and cut off are told apart.
- **Connector sign-in:** a token lifetime sent as text or with a fraction failed the sign-in; GitHub's refusals, which come with HTTP 200, were not understood, so a sign-in that had ended was tried for ever.
- **Config file:** a paused schedule ran after an import; a planner node of the other cluster failed every run; the count of settings included those that are never taken.
- **Default planner:** after its node was removed, every new task was refused. It is Auto then.

**Left:** a command over SSH that leaves a program running in the background without redirecting its output counts as not finished until its time limit; what a program wrote before it hung at its start is not shown (the node sends it only when the program ends by itself); a file imported from another cluster loses *Start when* and *Then start*; after a save that failed on a full disk, a removed connector, server or API is back after a restart (the page says the save failed).

**Tried for real:** a password asked for as a question by OpenSSH 9.6 with PAM.

**Untested:** the real cluster; real GitHub sign-in, Discord and ntfy servers.
