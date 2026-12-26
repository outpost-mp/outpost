# Installing at first boot (cloud-init)

Part of the [Outpost user guide](USER-GUIDE.md). For machines that are made by a tool, such as Proxmox, Terraform, a cloud provider or a prepared image: a cloud-init file that installs Outpost the first time the machine starts. Outpost has no Terraform provider and needs none: pass one of these files as the machine's user data (`user_data`, or *cicustom* on Proxmox).

## A controller

```yaml
#cloud-config
package_update: true
packages: [curl, ca-certificates]
runcmd:
  - |
    set -eu
    mkdir -p /root/outpost-install && cd /root/outpost-install
    a=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')
    b=https://github.com/outpost-mp/outpost/releases/latest/download
    curl -fsSLO --retry 5 "$b/outpost-linux-$a"
    curl -fsSL --retry 5 "$b/SHA256SUMS" | grep " outpost-linux-$a\$" | sha256sum -c -
    chmod +x "outpost-linux-$a"
    "./outpost-linux-$a" install controller
```

Then open `https://ADDRESS:8443` and choose the admin password. Do it as soon as the machine is up: whoever opens the page first chooses it. By default only visitors from a local network are let in for that, so on a cloud machine with a public address either come in through a [private network](remote-access.md), or add your own address: `install controller --setup-allow-from 203.0.113.7`. Never use `any` there.

If nodes reach the controller by a name or by another address than the machine's own (a cloud machine's public address is one), add `--advertise https://NAME:8443`.

For one fixed version put `releases/download/v1.6.0` in place of `releases/latest/download`.

## A node

Open **Add node** on the Nodes page and copy the code: the long text after `--join` in the Linux command.

```yaml
#cloud-config
package_update: true
packages: [curl, ca-certificates]
runcmd:
  - |
    set -eu
    mkdir -p /root/outpost-install && cd /root/outpost-install
    a=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')
    b=https://github.com/outpost-mp/outpost/releases/latest/download
    curl -fsSLO --retry 5 "$b/outpost-linux-$a"
    curl -fsSL --retry 5 "$b/SHA256SUMS" | grep " outpost-linux-$a\$" | sha256sum -c -
    chmod +x "outpost-linux-$a"
    "./outpost-linux-$a" install node --user admin --join CODE
```

- **`--user`** is the account the node runs as, and it must exist: the one your image or the `users:` part of the file makes. When it does not, the install stops before it uses the code. Without it the node runs as root, because cloud-init does.
- **A code works once, for an hour**, and is forgotten when the controller restarts. So make it right before the machine, and make one for each node. There is no code for a whole group of machines.
- **The code is a secret until it is used.** User data can often be read from inside the machine and in the provider's web page, and Terraform keeps it in its state file. After the node has joined the code is worth nothing.
- The newest release may be newer than your controller. Update the controller first, or name the controller's version as above.
- For an image that many machines are made from, install nothing in the image. A node that was joined and then copied makes two machines with one identity.

## When it did not work

`sudo cat /var/log/cloud-init-output.log` has the output of these commands, and `sudo cloud-init status --long` says whether they failed. After the install, the logs are those of any other: see [Troubleshooting](troubleshooting.md).

Both files were run by cloud-init on Ubuntu 24.04 with release 1.6.0 (in a system container, with the file given locally). They have not been run by a cloud provider or Proxmox.
