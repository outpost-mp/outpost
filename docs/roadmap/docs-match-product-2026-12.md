---
title: Docs checked against the code, number by number
status: Built (this PR); documentation and help text
size: S
manual: Documentation and help text only; the doc drift tests check links, named files, routes and settings names, not whether a number is true.
---
A third pass over the README, the user pages, the API page and the command-line help, this time by looking up the
constant, route, flag or label behind each concrete claim in the code (about 650 claims). Nothing was tried on a running
copy in this pass: the pass before it did that.

- **Numbers that were wrong:** the sign of life in a streamed API answer comes every 15 seconds (not 30); local usage is
  kept 400 days (not 24 months); a pasted link is read up to 4 MB (15 MB for a PDF or office file), not 1 MB; two scripts
  per person and eight in all run at once (not two in all).
- **Behaviour that was described wrongly:** an admin's Full access token can list saved SSH servers and run commands on
  them (`outpost ssh` depends on it), only changing them needs the browser; only a command's output files over 1 MiB go
  through port 8444, big task files going to a node come from the controller's own port; a Mac as a pool's main node
  counts three devices; the nightly promotion counts its three hours from when CI started; the install command checks
  checksums, the controller checks their signature.
- **Names that did not match the app:** *Chat and images*, *Image and video models*, *Hold back new images and clips…*,
  *Keep exact prompts*, *Include task prompts*, the answer menu (Copy message, Details), the **Hugging Face** tab of
  *Add a model*, the saved task menu's *Duplicate*, and three quoted messages in Troubleshooting.
- **Help text:** `outpost` now lists `--allow-write` for `install controller`, and the client's help lists `--timeout`
  for `ask` and `--mmproj` and `--sha256` for `models add`.

Left alone: `docs/install.md` says the installer opens port 8444 in Windows Firewall "when one is active"; on Windows the
rule is added whether or not the firewall is on. That page is being edited in another pull request.
