---
title: Chats read calendars, contacts, subtitles, emails, notebooks and map files
status: Built (this PR); untested on the real cluster
size: S
release: 1.5
checks: live.read-more-types
---
More popular text formats are read as UTF-8 text, like code and logs (`textExts` in `docextract.go`): calendars `.ics`/`.ical`, contacts `.vcf`, subtitles `.srt`/`.vtt`, saved emails `.eml`, Jupyter notebooks `.ipynb`, map files `.geojson`/`.gpx`/`.kml`, `.plist`, Org, AsciiDoc, MDX, and source files for HCL/Terraform variables, Nix, CMake, Groovy, Zig, Julia, Elixir, Erlang, Haskell, OCaml, Clojure, F#, VB, Solidity, assembly, XAML and .csproj. The browser's own filters were behind the controller: `DOC_EXT` in `web/tools.js` and the chat file picker's accept list missed several types the controller already read (such as `.proto`, `.scad`, `.tex`), so a picked or dropped file could be left out before it was sent; `TestWebAcceptsEveryTextType` now keeps both in step with `textExts`. An `.eml` with a base64 or non-UTF-8 body is read as it is (raw MIME) or refused; there is no MIME decoder (judgement call).
