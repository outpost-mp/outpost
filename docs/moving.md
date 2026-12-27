# Moving the controller

Part of the [Outpost user guide](USER-GUIDE.md). A new machine, a new address or port, an older backup, and certificates that are replaced or expire: what comes back by itself, what needs one command, and what to do with the old controller.

## What a move keeps

Everything a person made is in the controller's data folder (`/var/lib/outpost/controller` for the Linux service): accounts, sign-ins, API tokens, chats, projects, tasks, settings and saved keys, the list of nodes with their settings and pools, and the certificate. A node trusts the controller by its certificate's fingerprint and the controller knows a node by its key, and both are in that folder. So a controller that is moved with its data is, to every node, the same controller. Nothing has to be done on a node as long as the address it was joined with still leads to the controller.

Two things are not in the data folder: the port and the address given to nodes (`--listen` and `--advertise` are part of the service), and, in a backup, the big files (model files, llama.cpp builds, release files).

## To another machine

**With a backup** (the usual way; any system, any processor type):

1. On the old controller: *Settings → Storage and backup*, type a passphrase and click **Download backup**. Copy the file to the new machine. Then stop it for good: `sudo outpost uninstall controller` (the data stays on its disk), or `sudo systemctl disable --now outpost-controller`.
2. On the new machine, in the folder with the backup, download Outpost and restore (`arm64` in place of `amd64` on an Arm machine):

   ```bash
   curl -fsSLO https://github.com/outpost-mp/outpost/releases/latest/download/outpost-linux-amd64
   chmod +x outpost-linux-amd64
   sudo ./outpost-linux-amd64 install controller --restore outpost-backup-….opb
   ```

   It asks for the passphrase. The restore prints the port and address the old controller had; to keep them add `--listen :PORT` (and `--advertise https://ADDRESS:PORT`, when the new machine answers at the old address).
3. Sign in with the same password. Models show as failed with "click Retry" until they are downloaded again; nodes that hold a model go on using their copy.

On Windows, macOS or a machine without systemd, where the controller is run by hand, `outpost install controller --restore FILE --no-service` only unpacks the backup into the data folder (`--data DIR` for another one); it needs no administrator rights. Then start `outpost controller` as before.

**By copying the data folder.** Stop the controller first, copy the whole folder (keep owner and permissions: `rsync -a` or `cp -a`), run `sudo ./outpost-linux-amd64 install controller` on the new machine with the same `--listen`, and start. This also brings the model files. Between processor types or operating systems use a backup instead: the folder holds programs for the old machine (`agent/`, the built-in node's llama.cpp), and file names that Linux allows are not all possible on Windows or macOS.

**The address.** When the new machine takes over the old one's address, or the DNS name the nodes were joined with now leads to it, every node is back within seconds, with its settings and pools. When the address or the port is different, the web UI says so at the top after the first start, and each node needs one of these, once:

- `outpost repin --controller https://NEW-ADDRESS:PORT` on the node, as the account the node runs as (on a Linux node that is your own account, so without `sudo`), or with `--data DIR` naming its data folder. The node checks that the controller it trusts answers there, saves the address, and connects, also while it is running. If it answers `flag provided but not defined: -controller`, the program in `/usr/local/bin` is from before 1.5.17: updates from the web UI do not replace it ([more](operations.md#commands-you-type-after-an-update)). Use the **Add node** command below instead, or update that program with the command the old controller's Nodes page shows for the node. If nothing answers there, or something with another certificate does, nothing is changed.
- or the **Add node** command again. A node that joins again at the controller it already belongs to stays the node it was: same name, settings, pool and history, no second entry in the list. Node and controller each prove to the other that they are the ones they were; a join code from any other controller makes the node a new node there, as before. A machine cloned together with its node's data folder becomes a new node too when it joins while the original is connected.

The same goes for a controller that stays where it is and gets a new address or port: change `--listen` or `--advertise` with `sudo outpost install controller --listen … --advertise …`, then point the nodes at it.

## The old controller

Stop it for good before the new one starts, or right after. Two controllers with the same data both run saved and scheduled tasks, send notifications, and write nightly backups (into the same folder, when that is a network share, where each also deletes the other's older copies). Nodes are not at risk from it: a node goes only to the address it was given, so no node returns to the old controller by itself.

If nodes can still reach it (the old machine comes up again under the old address or DNS name), it treats them as its own, with the settings it remembers. What it does not know from the time since, it cannot keep: jobs it did not start are cancelled, and connector programs installed on nodes later are removed. A controller that meets a node which was last connected to another copy of its data says so at the top of the web UI; shut down the copy you do not mean to keep. It can tell only when the other copy has been restarted since the two parted, so do not count on the notice.

## An older backup, or a rolled-back snapshot

Restoring a backup that is older than what the nodes have lived through works, with these edges:

- **A node added after the backup** is not known. The web UI names its address, and the node's log says to join again; it is not wiped, and its models stay. Run the **Add node** command on it.
- **A node removed after the backup** is in the list again, offline for good (it deleted its own config when it was removed). Remove it again.
- **A certificate replaced after the backup**: the nodes trust the new certificate and the restored controller has the old one, so every node refuses it and its log names both fingerprints. If you still have the certificate and key, put them in again under *Settings → Security and tokens → HTTPS certificate*: the nodes then connect by themselves. Otherwise run `outpost repin --fingerprint …` on each node, with the fingerprint from that Settings page.
- Chats, tasks, settings and accounts from after the backup are gone. Chat caches that nodes kept for chats the backup does not know are deleted by the nodes after 30 days.

## Certificates, keys and codes

- **The controller's certificate.** Nodes, the command line client and `outpost doctor` go by its fingerprint, not its dates, so nothing between the controller and its nodes stops when it expires: nodes stay connected, come back after a restart, new nodes join. Browsers and API clients that check dates do stop. The certificate Outpost makes for itself lasts ten years. For one of your own (*Settings → Security and tokens → HTTPS certificate*) the web UI shows a notice from 30 days before its end and after it. One that Outpost issued from its own authority ([a certificate other apps trust](operations.md#a-certificate-other-apps-trust)) is renewed by Outpost 60 days before its end, and the authority's `ca.crt` and `ca.key` move with the data folder and the backup. At a new address, add the address to the list on that card and issue again, or apps that check names refuse it. Replacing it needs no node to be online: connected nodes are told the new fingerprint, and a node that was off gets in with the old one and is told then, also across a controller restart (the last 4 replacements are covered).
- **Node keys** do not expire. To give a node a new key, remove it in the web UI and add it again.
- **Join codes** last an hour, work once, and are forgotten when the controller restarts: make a new one after an update or a move.
- **Sign-ins and API tokens** move with the data. Sign-ins end after their usual time; a browser that is still signed in at the old address has to sign in at the new one.
- **The backup passphrase** cannot be recovered, and neither can `secret.key`, which encrypts the saved keys in the settings: both are reasons to keep a backup you have tried.

Project repositories in a data folder that another account copied need git 2.38 or newer on the controller; with an older git, give the folder to the account the controller runs as (`chown -R`).

## Trying it

`testing/move_drill.py` moves a controller with three nodes and a memory pool in all these ways on one machine and checks every statement above that can be checked there. It has not been tried between real machines, on Windows or on macOS.
