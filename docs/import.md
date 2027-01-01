# Import from other apps

**Settings → Import** brings your chats, memory, instructions, projects and skills over from another AI app. Each
person imports for themselves; no admin is needed.

1. Get the export of the other app (table below). Most come as a zip by email, within minutes to a day.
2. Drop it on the page, or select **Choose files…** or **Choose a folder…**. Several files and apps at once are fine.
3. Look through what was found. New things that fit are selected. Instructions can be changed right there.
4. Select **Import**. You can leave the page while it works.

Nothing is saved before step 4. The files stay on the controller until the import is done or canceled, for two hours at
most, and are never part of a backup.

## Where to get the file

Menus as the apps had them in January 2027. Only Claude and ChatGPT tell much about what is in their files, and most
apps don't document the format, so a reader can fall behind when an app changes it. If a file is not understood, the page says so.

| App | How | What comes over | What is not in the export |
| --- | --- | --- | --- |
| Claude | On the web or in Claude Desktop: Settings → Privacy → Export data. Add every zip you get | Chats, memory, projects with instructions and documents | Files you attached, profile preferences, artifacts |
| ChatGPT | Settings → Data controls → Export data | Chats, custom instructions, memories saved during those chats | Projects, GPTs, the full memory list |
| Gemini | takeout.google.com: only My Activity, only Gemini Apps, format JSON | Chats | Gems, saved info |
| Microsoft Copilot | Microsoft privacy dashboard: Copilot app activity history, export (CSV) | Chats | Memory, settings |
| Grok | Settings → Data controls → Download account data | Chats, projects | |
| DeepSeek | Settings → Data → Export data | Chats | |
| Mistral | admin.mistral.ai: Export | Chats | |
| Perplexity | Account → Export my data | Chats, as far as they can be read | |
| Open WebUI | Settings → Data controls → Export chats | Chats | |
| LM Studio | The folder `.lmstudio` in your home folder | Chats, system prompts of presets, connectors to set up | |
| Claude Code, Codex, Gemini CLI, Cursor | The folder `.claude`, `.codex`, `.gemini` or `.cursor`, or single files such as `CLAUDE.md`, `AGENTS.md`, `.claude.json`, `claude_desktop_config.json` | Instructions, skills, connectors to set up | Hooks, plugins, agents, commands, session logs, sign-ins |

Meta AI is missing because Meta does not publish how its export is built. For an app whose export has no memory, ask it to list
everything it remembers about you, and add that under **Settings → Memory**.

Folders hidden by a leading dot: press Cmd+Shift+. in the macOS file window, Ctrl+H on Linux. Of a folder, the browser
sends only files that can be imported, and never sign-ins, keys or logs. A zip is sent whole.

## Where things end up

- **Chats** go under **Archived chats** (the filter of the sidebar), so that years of history don't bury your own.
  Search finds them, and writing in one brings it back. Pictures and files of a chat don't come over. Importing the same export again adds only chats that are new.
- **Instructions** are added below your own, or replace them with **Replace mine**. Those of chat apps are used for every chat, those of
  coding tools for every task; you can change that for each.
- **Memory** has room for 100 facts for each person. Facts of a project come over with that project.
- **Projects** become projects here, with their instructions, and their documents in Artifacts.
- **Skills** arrive switched off. Read each one, then switch it on under **Skills**.
- **Connectors** (MCP servers) are not imported, because they reach other systems. The page lists them, and an admin's **Set up…** opens
  the form with the address or program filled in. Keys in the file are left out; only their names are shown.

One import reads at most 10,000 chats and saves at most 512 MB of their text; import the same file again for more text.

**Remove them…** on the page takes the imported chats away again, except those you have used since.

The text of imported chats counts as outside content: when a chat with it is carried on, tools ask before they change anything.
