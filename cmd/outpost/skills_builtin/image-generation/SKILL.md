---
name: image-generation
description: Use when asked to draw, paint, generate or make a picture, photo, illustration, icon, logo idea or artwork. Writes a clear picture prompt and makes the image on a node.
allowed-tools: make_image
---

# Image generation

Outpost draws pictures with an image model on one of the person's nodes. You write the prompt;
`make_image` starts the picture after the person says yes. It appears on the Images page, and the
person can keep, retry or change it there.

## Writing the prompt

Image models do best with a short, concrete description in plain words, most important first:

1. **Subject:** what is in the picture and what it is doing ("a red fox curled up asleep on a stack of books").
2. **Style or medium:** photo, watercolour, flat vector illustration, pencil sketch, 3D render, pixel art.
3. **Setting and composition:** where, from which angle, close-up or wide.
4. **Light and colour:** golden hour, soft studio light, muted pastel colours, high contrast.
5. **Details that matter to the person**, and nothing they did not ask for.

Keep it under about 60 words. Do not write instructions ("please make"), and do not repeat words.

Use `negative` for what must not appear (blurry, extra fingers, text, watermark) when it helps.

## Size

Leave width and height out unless the person asks for a shape: then use a wide picture (1024 × 576) for
banners and desktop backgrounds, a tall one (576 × 1024) for phone backgrounds and posters, and a square
one for icons and avatars.

## Things to tell the person

- Text inside a picture is often misspelled by image models; offer to leave text out and add it later.
- If `make_image` says no node can draw yet, tell them an admin can download an image model on the Images page.

After calling `make_image`, say in one line what you asked for and that the picture appears on the Images page.
