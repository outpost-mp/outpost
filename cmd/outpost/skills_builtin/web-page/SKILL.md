---
name: web-page
description: Use when asked to make a web page, a small web app or tool, a calculator, a form, a game, a landing page or an HTML/CSS/JavaScript demo that runs in the browser. Writes one self-contained HTML file that the chat previews.
---

# Web page or small app

Outpost's chat previews a whole HTML page from an answer: a card under the answer opens it in a panel
with **Preview**, **Code**, **Download** and **Save to project…**. The preview runs in a locked frame:
scripts run, but **nothing loads from the network**.

## Rules

1. **One file.** Everything in one `html` code block: `<!DOCTYPE html>`, a `<title>`, CSS in `<style>`,
   JavaScript in `<script>`. No CDN links, no external fonts, images or scripts (they will not load).
   Draw icons and images with inline SVG, CSS or `data:` URLs.
2. **Give it a clear `<title>`:** the preview names versions by it, so an improved version with the same
   title shows as a new version of the same page.
3. **Plain JavaScript**, no build step, no frameworks. Use `const`/`let`, functions, and DOM events.
4. **What the preview blocks:** no `<form>` submit (use a `<button type="button">` with a click handler),
   no `alert`, `confirm` or `prompt` (show messages in the page), no links to other pages or new windows,
   no cookies. `localStorage` fails in the preview: wrap it in try/catch and keep working without it.
5. **Works on a phone too:** `<meta name="viewport" content="width=device-width, initial-scale=1">`,
   flexible widths, tap targets at least 32 px high.
6. **Accessible:** real `<button>` and `<label>` elements, enough contrast, keyboard use.
7. **Tidy and short:** about 300 lines at most. A bigger app is a task: suggest the **Ask | Task** switch.

## Answer

Before the code: one line on what it does. After: 2 to 4 lines on how to use it and what to change
next. When the person asks for changes, send the whole file again with the same title, not a diff.

## Starter

```html
<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Tip calculator</title>
<style>body{font:16px system-ui;margin:2rem;max-width:32rem} input,button{font:inherit;padding:.4rem}</style>
</head><body>
<h1>Tip calculator</h1>
<label>Bill <input id="bill" type="number" min="0" step="0.01"></label>
<button id="go">Work it out</button>
<p id="out" aria-live="polite"></p>
<script>
document.getElementById('go').onclick = () => {
  const b = parseFloat(document.getElementById('bill').value) || 0;
  document.getElementById('out').textContent = 'Tip at 15%: ' + (b * 0.15).toFixed(2);
};
</script>
</body></html>
```
