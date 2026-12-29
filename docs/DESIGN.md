# Outpost web UI design guide

Rules for anyone adding or changing the web UI in `web/`. They describe what the UI already does, so a new screen looks like it was always there. The review behind them is in the project files (`reviews/ui-consistency-review.md`). Desktop first, clean and space efficient, and it must work with more than 10 nodes and on a phone.

Some of these rules are enforced by `cmd/outpost/web_terms_test.go` and `error_text_test.go`, which run in CI on every pull request (see [Automatic checks](#automatic-checks)).

## 1. Words

**Names for things.** Use one name for one thing, everywhere: labels, toasts, hints, error text, docs.

| Say | Not | Notes |
| --- | --- | --- |
| **chat** | conversation, thread (for a chat) | A **project** has one **project chat** and many **threads**. A thread is work started from the project chat. |
| **task** | job (for user work) | **Job** is only for a single call or command sent to a node (Recent jobs). |
| **saved task** | saved chat, template | Listed on the Scheduled page. |
| **Artifacts** | Stash, Resources, knowledge base | Capital A when it names the page or feature. Folders and files inside it are **searchable files** in a project. |
| **images** | pictures (as a feature name) | Settings → Images, "Chat and images" token, the Images role. A prompt may still say "Describe the picture". |
| **Allow commands** | exec, exec-enabled node | The node setting that lets a node run commands. Say "a node that allows commands". |
| **cap** | limit (for money) | The monthly **cap** and a task's spending **cap**. **Limit** is for storage, size and time. |
| **node** | machine, worker, host | In update tables "machine" is allowed because it includes the controller. |
| **model control** | | Automatic or Manual, in a node's details. |
| **details** | card (for a node) | Nodes are rows with a details panel, not cards. |

**Needs you** is the term for anything waiting on the person. (The same words everywhere, also in projects.)

**Spelling and style.**
- US English: color, license, gray, canceled in prose (the status word is **Stopped**).
- Sentence case for every label, button and heading. Proper nouns and the product name keep their capitals. Section titles drawn in small capitals by CSS (`.section-head h2`) are still written in sentence case.
- Write **for example**, never "e.g.". Write **select**, not "tick".
- Settings paths read **Settings → Section**, for example "Settings → Security and tokens". Use the section name as it appears in the Settings sidebar. Never mention a screen that no longer exists: "the node's card", "the Updates tab".
- Numbers: "1 image", "2 images". Use the real unit and a space: "16 GB", "8 tokens/s".
- Placeholders show what to type and may include an example ("For example: nightly script"). A placeholder never replaces a label: give every input a visible label or an `aria-label`.

**Buttons.**
- Start with a verb: **Save**, **Add node**, **Load on…**, **Download .zip**, **Check now**. Use the object when it is not obvious: **Save instructions**, not just **Save**, when two forms share a page.
- A button that opens a dialog before acting ends with an ellipsis: **Rename…**, **Delete…**, **Move to project…**. The dialog's action button repeats the verb without the ellipsis.
- A dialog has **Cancel** on the left and the action on the right. Use **Cancel**, not Close, when nothing has been done yet. **Close** is only for read-only panels and the **×**. **Done** ends a multi-step flow.
- Destructive actions are `button.danger` (red text) and always confirm with `askConfirm`, naming what is lost and what is kept: "Delete this task, its chat and its files?".
- Toasts are short and past tense: "Chat deleted", "Settings saved", "Link copied". A failure reads "Rename failed: reason".
- Never ask the person to read a status in lower-case code words. `label()` in `app.js` turns an API status into **Succeeded**, **Failed**, **Stopped**, and so on.

## 2. Components

All of these exist in `web/style.css`. Reuse them. Do not add a one-off style for something the list covers.

| Need | Use |
| --- | --- |
| Primary action (one per view or dialog) | `button.primary` (solid blue) |
| Other actions | plain `button`, or `button.small` in dense rows |
| Dangerous action | `button.danger` |
| A page's title and tools | `.section-head.page-head` (20 px sentence-case title, optional muted `.sub`, `.spacer`, full-size buttons on the right). Artifacts and Scheduled use `h1` styled the same way. Every top-level page has one. |
| A heading inside a page | `.section-head` (small upper-case muted title, optional `.sub`, `.spacer`, buttons) |
| A group of related controls | `.card` (panel color, 1 px `--line` border, 10 px radius) |
| Status | `pill('state')` from `app.js`, never a hand-written span |
| Count in the sidebar | `.badge` (`.badge.warn` for attention, `.badge.upd` for updates) |
| Hint text under a field | `.hint` or `.sub` (muted, 12 px) |
| Question from a thread or task | `askCard` in `web/askcard.js`: lettered choices, one click when there is one question; a plan or several questions have a button of their own; answered it folds to the choice. What a click merges or starts is told in `--ink` from Outpost's own data, never in the model's words |
| Thread under an answer | a light line (`pjThreadCards`): curve, state icon, title, moving dots while it works. No box around it |
| What the person wrote in a thread, in the project chat | `pjHeard`: one light line with a link to the thread, no buttons |
| File beside a thread | `web/filebeside.js`: the file takes the room beside the conversation, which stays usable; under 480 px of room it covers the page |
| Empty state, whole page | a dashed card with one bold line and one muted line saying what to do next |
| Empty state, inside a list | muted text: "No tasks yet." |
| Primary action in a list | blue only on the one row Outpost recommends (Add a model, Suggested); plain buttons on the rest |
| Many items | a table or list with sticky filters, not a grid of cards (Nodes, Models, Updates are lists) |

**A long list needs a plan.** Anything that can have more than 10 rows must have a filter or search once it passes about 8, a group or sort order, and a "Show more" instead of unlimited height. Check it with `testing/e2e/manynodes.py` (25 simulated nodes).

**Icons.** Monochrome only. Icons are SVG symbols in the sprite at the top of `web/index.html` (`i-clip`, `i-doc`, `i-pin`, `i-link`, `i-search`, `i-bulb`, `i-image`, `i-users`, `i-think`, `i-chat`, `i-edit`, `i-copy`, `i-reply`, `i-redo`, `i-download`, `i-branch`, and the status icons); they take the text color, so they work in both themes. In a template write `<svg class="gly" aria-hidden="true" focusable="false"><use href="#i-clip"/></svg>`. The buttons under a chat message and in a chat's heading use these drawn icons, so they look the same on every system; plain text glyphs (＋ ★ ▶ ⋯) are fine elsewhere. **Color emoji are not used** in the UI. The one exception is the reaction picker on a message (👍 ❤️ 🎉 👎 😕), because the emoji is the content. A button with only an icon has both a `title` and an `aria-label`. Write the plus sign as ＋.

## 3. Tokens

All colors come from the `:root` variables in `style.css`: `--bg --panel --ink --muted --line --accent --accent-fill --accent-ink --good --warn --bad --tint --bar --side`. The dark theme redefines them. Rules:

- Never write a hex color in a rule. Never write a `var(--x, #hex)` fallback: the token always exists. Use `color-mix(in srgb, var(--x) 15%, var(--panel))` for a tint.
- Never use an undefined token. (`--border`, `--surface-2` and `--text` once were, and silently drew nothing.)
- Text on `--accent-fill` is `--accent-ink`. Text on `--warn` is `--warn-ink` (white in light, near-black in dark).
- Every text token must reach 4.5:1 on `--panel` and `--bg` in both themes. A test checks this.
- Do not rely on color alone: a status has a word or a symbol too.

**Type scale** (px): 11 (pills, badges), 12 (hints, table headers, small buttons), 13 (body in dense panels), 14 (body), 15 (card titles), 18 (page titles on phones), 20–22 (empty-page headings and big numbers). Some older rules use 11.5, 12.5 and 13.5; do not add more half sizes.

**Radius** (px): 6 (chips, small inputs), 8 (buttons and fields), 10 (cards), 12 (large cards), 999 (pills and badges).

**Spacing:** 4, 8, 12, 14, 18, 24.

## 4. Behavior

- **Loading:** show the last known data at once and update it in place. For a slow action, disable the button and change its label to "Working…" or "Saving…". Never leave a blank panel.
- **Errors:** say what failed and what to try. "Could not list branches: reason". Never show a raw status code or a stack trace. The wording rules are in [section 8](#8-error-messages). A toast for a passing error, an inline note (`.note.warn`) for one the person has to act on.
- **Empty:** see Components. Say what the page is for and how to fill it, in one sentence.
- **Confirm** every delete, restore, rollback, restart and bulk action. Do not confirm saves or toggles.
- **Unsaved edits** in a settings form or a draft are guarded by `guard.js` (leaving the page asks first).
- **Keyboard:** every action has a keyboard path. Menus open with Shift+F10, F2 renames, Del deletes, Esc closes the top-most dialog or pane, Ctrl+K opens the command palette.
- **Motion:** quiet and short. Controls ease between states in 120 ms, and dialogs, menus and toasts arrive in 120 to 160 ms; the rules are the zero-weight "Feel" block at the end of `style.css`, so a new control gets them without any CSS of its own. Do not animate anything that redraws on a server push (a list row, a menu inside one): it would flicker. Wrap any new animation in `prefers-reduced-motion`. A hovered or pressed button is tinted by that block; do not add a one-off hover color.
- **Live updates:** state arrives by server push; do not add timers that redraw a whole page, and keep scroll position and open details when a list redraws. Draw through `setHTML` or `swapHTML` (`app.js`), not `innerHTML`: they give the keyboard focus back to the same control after a redraw, and hold a redraw while a control in it is being pressed, so the click is not lost.

## 5. Responsive

- Breakpoints: 900 px (the task and chat panes become full pages) and 640 px (phone: the sidebar becomes a drawer, tables drop their least important columns).
- Check every new screen at 1440, 900 and 390 px wide, in light and dark. Nothing may scroll sideways. Tap targets are at least 32 px high on a phone.
- On a phone, put one icon for one action in the top bar. Do not repeat the same ＋ in the page header.

## 6. Accessibility

- Every input has a label or `aria-label`. Placeholders are examples, not labels.
- Dialogs trap focus, close on Esc and return focus to the button that opened them (`dialogs.js` and `confirm.js` do this; use them).
- Group toggles have `role="group"` and `aria-pressed`. Status changes that appear without a click use `role="status"`.
- Use real `button` and `a` elements. A clickable `div` must have `role="button"` and `tabindex="0"`. A table row that opens something has a `button.row-btn` around its name; the rest of the row may stay clickable for the mouse.
- Something that finishes on its own and is worth hearing (an answer, a failure) is said with `srSay()`; `toast()` already does. Never put `aria-live` on a list or a chat that redraws.
- A row of tabs uses `tabKeys()` (arrow keys move, Tab leaves). A menu takes the focus when it opens, moves with the arrow keys and gives it back.
- Each page has one `main` area and one level-1 heading. What is off screen, such as the closed phone drawer, is `inert`.
- `testing/e2e/a11y.py` checks these on every page.

## 7. Process

- A new screen or a new pattern needs a mockup first (one HTML file, each image beside its notes, click to enlarge). A change that follows this guide needs none.
- Update the matching page under `docs/` for any wording a person can see (Settings names, button labels).
- When the guide and the UI disagree, fix the UI, or change this guide in the same pull request and say so.

## 8. Error messages

These hold for the web UI, the command line client, the API and the logs.

- **Two parts: what went wrong, then what to do.** "the disk is full: free some space, then try again". Join them with a colon or a full stop. If there is truly nothing to do, say what that means ("the node is already online, so there is nothing to wake").
- **Name the place** where the fix is: the page, the setting (Settings → Section) or the command. The same text is read in a browser, a terminal and an API client, so do not write "click here" or "above".
- **Start in lower case, with no full stop at the end,** in Go. `toast()` makes the first letter a capital when the text stands alone, and a prefix such as "Rename failed: " still reads well.
- **Do not guess.** If there are two likely causes, name both ("it may have been deleted, or the link or ID is wrong"). An item that is not there and one the caller may not see get the same text.
- **Use what is there** (`cmd/outpost/explain.go`): `gone("chat")` for a missing item, `msgBadRequest`, `msgNodeOffline`, `msgAdminOnly`, `httpSays(code)` for another server's status, and `explainErr(err)` for an error that is logged, saved or shown. It adds the advice for causes from the system and the network (disk full, no permission, connection refused, no answer in time, name not found). `writeJSON` and `errf` add it on their own.
- **Log lines** say what the failure means for the person, not which function failed: "could not save the node history; the charts lose this part at a restart: …".
- **In the web UI** use `api()` or `send()` for requests: they put "the controller did not answer" and an answer without a text into words (`httpFail`).
- Some code sorts errors by words in their text. Before changing one, search for it, and keep the words in `explainReserved` out of new advice.

## Automatic checks

`cmd/outpost/web_terms_test.go` runs with `go test ./...` in the existing CI `fast` job, so no separate job is needed.

- **Banned words** in `web/*.js` and `web/index.html` (comments are skipped): licence, colour, grey, "e.g.", saved chat, "Settings ›", "on its card", exec-as-a-setting-name, "Publish to Updates", "Settings, Pictures", "Chat and pictures", `class="send"` and color emoji (the reaction picker line in `chat.js` is exempt). The message names the word to write instead. Add a row to `bannedUI` when a new term is settled.
- **No color fallbacks:** `var(--x, #hex)` in `style.css` fails the test.
- **Error texts** (`error_text_test.go`): an answer or a job error that is only "bad request", "no such x", "node is offline", "HTTP %d" or a bare "failed" fails the test, with the helper to use instead. Add a row to `bareErrors` when another empty phrase turns up.
- **Theme contrast:** each text token on `--panel` and `--bg`, and `--accent-ink` on `--accent-fill`, must be at least 4.5:1 in light and dark.

Ideas that need a browser and are not automated yet, each a small Playwright script run by `sh testing/run_all.sh e2e`:

1. Walk every page at 1440, 900 and 390 px in both themes and fail on horizontal scroll, a button with no accessible name, or an input with no label (the review used exactly this check and found three).
2. Run `manynodes.py` at 25 and 50 nodes and fail when a page is taller than a fixed limit without a "Show more".
