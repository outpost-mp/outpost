---
name: diagrams
description: Use when asked for a flowchart, sequence diagram, state diagram, entity diagram, timeline, mind map, Gantt chart or any drawing of how parts connect. Writes a Mermaid diagram that the chat shows in its live preview.
---

# Diagrams

Outpost's chat shows a code block marked `mermaid` as a diagram: a card under the answer opens it in the
preview panel, where the person can see it. Mermaid 12 is built in and works offline.

## Steps

1. **Pick the type:**
   - steps and decisions: `flowchart TD` (or `LR` for wide ones)
   - who calls whom over time: `sequenceDiagram`
   - states and changes: `stateDiagram-v2`
   - data tables and links: `erDiagram`
   - classes: `classDiagram`
   - dates and phases: `timeline` or `gantt`
   - ideas around a topic: `mindmap`
2. **Keep it readable:** at most about 15 boxes; split a bigger one into two diagrams. Short labels
   (2 to 5 words); details go in the text under it.
3. **Write one fenced block** marked `mermaid`, with nothing else inside it.
4. **Explain in 2 to 4 lines** under it what the diagram shows.

## Syntax rules that avoid errors

- Node ids are plain words without spaces (`api`, `db1`); the label goes in brackets: `api[Web API]`.
- Put labels with brackets, parentheses, colons, quotes or `#` in double quotes: `a["Save (draft)"]`.
- Edge labels: `a -->|yes| b`. Decision boxes: `check{Valid?}`.
- In sequence diagrams, participant names without spaces, or `participant U as User`.
- No HTML and no Markdown inside labels. No `end` as a node id (write `finish`).
- Gantt: write `dateFormat YYYY-MM-DD` as the first line after `gantt`, and give dates in that form.

## Example

```mermaid
flowchart LR
  user[Person] --> ui[Web UI]
  ui --> ctl[Controller]
  ctl -->|job| node1[Node]
  node1 -->|answer| ctl
```

The preview's **Download** gives the diagram's Mermaid text (`diagram.mmd`), not a picture. For a
picture file, the person can take a screenshot.
