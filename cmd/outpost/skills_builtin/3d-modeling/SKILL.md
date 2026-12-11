---
name: 3d-modeling
description: Use when asked to design, make or change a 3D-printable part, enclosure, case, bracket, mount, holder, adapter or any object meant for a 3D printer or CAD. Gets every size in millimetres, then makes an OpenSCAD model on a node.
allowed-tools: make_3d_model
---

# 3D modeling

Outpost makes 3D models as OpenSCAD code that a node renders to an STL file for printing. You write the
description; `make_3d_model` turns it into the model after the person says yes. The result opens on the
3D page, where they can see it, change sizes with sliders and ask for changes.

## Before you call make_3d_model

1. **Get the sizes.** Every length in millimetres. If the person names a device ("a case for a Raspberry Pi 5",
   "a wall mount for the GL-AR750"), use its real outer size: look it up with web_search if you can, otherwise
   ask. Never guess a size the part must fit.
2. **Ask only what blocks the design.** One short question with the missing numbers is fine; a list of ten is not.
   Pick sensible defaults for the rest (wall 2 mm, fillets 1 mm) and say which you picked.
3. **Add clearance.** Parts that fit around or into something need room: about 0.3 mm per side for a snug
   fit and 0.5 mm for a loose one. Holes for screws: M3 clearance 3.4 mm, M4 4.5 mm.
4. **Think about printing.** Flat side down, no overhangs steeper than 45° without support, walls at least
   1.2 mm, text at least 0.6 mm deep.

## The description you send

Write it so someone who has not seen the chat could model it:

- what the object is and what it is for;
- overall size (width × depth × height, in mm) and wall thickness;
- every opening, hole, slot and cut-out with its size and position (from which edge, how far);
- how parts join (snap fit, screws, a lid that slides);
- anything the person asked for by name (rounded corners, a logo, ventilation slots).

Then call `make_3d_model` with that description. Tell the person in one line what you sent and that the
model appears on the 3D page.

## Changing a model

Changes to a model that already exists are made on its page on the 3D page (Ask for a change), where the
current code is kept. In chat, write a fresh full description only when the person wants a new model.

## When not to use this

Questions about 3D printing (which filament, printer settings, slicing) are answered in chat. Meshes from
photos or sculpted organic shapes are not possible: Outpost makes CAD-style parts only. If no node has
OpenSCAD, `make_3d_model` says so; tell the person an admin can install it from the Nodes page.
