---
title: Fixes from reading the Nodes, Models, New image and New 3D model pages
status: Built (this PR); untested on the real cluster
size: S
release: 1.0
e2e: read_nodes.py
---
The scripts behind these pages were read line by line. Fixed:

**Nodes**
- A plain user's page asked for a node's history, which only admins get, when it was opened at that node.
- The "No node has Go" notice installed on the recommended node when another one was picked and the list was drawn again meanwhile. It keeps the pick.
- A slow **Attach a model server** answer closed or wrote into the dialog of another node, and emptied the key typed there.
- A node's recent jobs said "No recent jobs" when the cluster's newest jobs simply ran elsewhere. The controller sends each node's own newest jobs now ([web-read-totals.md](web-read-totals.md)), and plain users, who are sent no jobs, do not see the section.
- **Load model…** took over the context and extra arguments of a model that is no longer in the library for the model shown in its place. A saved setting of such a model says so.
- A running **Tune this model** shows again, with **Stop**, after a reload or a look at another node; a result shows for an hour.
- A node that works but dropped out often in the last days was labelled Failed instead of Ready or Working (its Unreliable badge stays).
- **See all models…** in Pick best did nothing when there was no suggestion.
- The Pause list stayed on "Pause now" after Cancel, and choosing it again did nothing.
- The details of the last node stayed open, with no way to close them, after it was removed.
- Nodes selected while a bulk action ran lost their selection when it ended.
- The pool preview could show the older of two link tests; a draft model came back after choosing None; five node operations were shown by their internal names.

**Models and updates**
- Two quick changes on Ready models: the second put the first one back. Changes are sent one after the other.
- Ready models offered embedding and speech models for chat roles and models without vision for Vision, and showed "Auto" while the chosen model was downloading or gone.
- A node whose update was cut off (power, network) could not be updated from the page again. Such an update counts as running for ten minutes only, as on the controller.
- **Stop** in Try a model on my chats could leave Start greyed out; its error, and the one in Clean up, stayed after a good answer.
- **Load on…**: an error or a success for one model landed in the dialog of another, and a double click sent two loads.
- The ▾ menu in the catalog closed by itself while another model downloaded; a sampler value that is not a number was saved as "not set"; plain users could not press **Show all models** or **Try a model on my chats…**.
- A picture attached to an unsent chat message is no longer lost when the controller comes back from an update: the page waits until nothing is unsent.

**New image and New 3D model**
- A video playing in Results stopped and jumped back every few seconds.
- **Use prompt** brings steps, cfg and count back too; pressing **Image** while on Image no longer resets the choices; an older search cannot replace a newer one; a node that is off is no longer named as fitting.
- A late answer could show another 3D model than the one picked and wipe the change being typed, or hide a design just started. Enter while choosing a Japanese, Chinese or Korean word no longer sends the text. The 3D view follows the system's switch between light and dark.

**Found and left:** the controller still sends the newest 50 jobs of the whole cluster, not some for each node. Its check of a saved role model still accepts one the role can never use (only the page's list was changed).

Untested: Firefox and Safari, a real input method, a real plain user's session, a real update of a controller.
