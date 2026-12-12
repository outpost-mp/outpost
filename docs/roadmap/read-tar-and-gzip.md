---
title: Chats read tar archives and gzip files
status: Built (this PR); untested on the real cluster
size: S
release: 1.5
checks: live.read-archives
---
`.tar`, `.tar.gz`/`.tgz` and `.tar.bz2`/`.tbz2` archives (source releases, log bundles, backups) were refused, and so was a single gzip file such as `server.log.gz`. `docextract_tar.go` reads them with the standard library (`archive/tar`, `compress/gzip`, `compress/bzip2`). The zip reader's loop became `archiveText` in `docextract_more.go`, so tar archives get the same listing, limits and choices as a `.zip`: up to 2000 names, up to 200 text files of 4 MB and 10 documents, 64 MB read in all, and `.git`, `node_modules` and archives inside are listed only. Only regular files are listed (no folders, links or devices). Because a compressed tar must be unpacked in order to be listed, at most 512 MB of tar stream and 100,000 entries are walked; past that the listing stops with a note, so a gzip bomb costs about a second. A damaged or cut-off archive keeps what was read before the damage. A `.gz` holding one file is read as that file (named without `.gz`, or by the name `gzip -N` stored), up to 64 MB unpacked: text is cut past that, and a document larger than that is refused. A `.gz` holding an archive or a binary is refused with a message. Not read: `.xz`, `.zst`, `.7z`, `.rar` (no standard-library reader).
