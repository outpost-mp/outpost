# Using your cluster away from home

The web UI, the APIs and the `outpost` command line all reach the controller on one port (8443). To use them
from outside your network, put your laptop or phone on a private VPN back to home. Do not forward port 8443
on your router: that puts the sign-in page on the internet for anyone to try.

Two ways are described here:

| | [Tailscale](#tailscale) | [WireGuard](#wireguard) |
| --- | --- | --- |
| Outside services | A Tailscale account; their servers introduce your devices to each other | None |
| Router changes | None | One forwarded UDP port |
| Works when your provider shares one public address between customers (CGNAT) | Yes | No |
| Certificate warning in the browser | None with `tailscale serve` | Once per device, as at home |

Nodes need no change. They keep talking to the controller over your home network.

## Before you start

- **Set the admin password at home first.** Until it is set, anyone who can reach the controller through a proxy on
  the same machine (which is what `tailscale serve` is) may be able to choose it.
- **Use a strong password.** The [sign-in limits](operations.md#sign-in-security-api-tokens-certificate-and-backups)
  still apply over a VPN.
- **Give scripts and tools their own API token**, with the least access that works (Chat only is the default), under
  **Settings → Security and tokens**.
- **Add new nodes from home.** The Add node command points at the controller's home address.

## Tailscale

Install [Tailscale](https://tailscale.com/download) on the controller machine and on each device you want to use,
and sign them all in to the same account.

### With `tailscale serve` (recommended)

`serve` gives the controller a name and a certificate that browsers, phones and tools accept, reachable only from
your own Tailscale network.

1. In the Tailscale admin console, on the **DNS** page, turn on **MagicDNS** and **HTTPS Certificates**
   ([their guide](https://tailscale.com/docs/how-to/set-up-https-certificates)). The machine's name then appears
   in public certificate logs, so rename it first if the name says something you would rather keep private.
2. On the controller machine:

   ```sh
   sudo tailscale serve --bg https+insecure://127.0.0.1:8443
   ```

   `https+insecure` means Tailscale does not check the controller's self-signed certificate on this one hop, which
   never leaves the machine. `--bg` keeps it running after a reboot. The command prints the address, like
   `https://controller.tail1234.ts.net`. `tailscale serve status` shows it again.
3. In Outpost, under **Settings → Security and tokens → Sign-in security → Reverse proxies to trust**, add
   `127.0.0.1`. Without this, every remote device looks like the same visitor, and one device's wrong passwords
   count against all of them.
4. From a device with Tailscale on, open the address from step 2 and sign in.

To undo it: `sudo tailscale serve --https=443 off`.

Do not use `tailscale funnel`, which is the public version of `serve`: it puts the controller on the internet.

Tools use the same address, for example `https://controller.tail1234.ts.net/v1` for the
[OpenAI-compatible API](chat-and-api.md). The `outpost` command line needs no `--fingerprint` there; if you have
`OUTPOST_FINGERPRINT` set for the home address, unset it, because this is a different certificate.

### Without `serve`

With Tailscale on the controller machine you can also open `https://100.x.y.z:8443` (the address
`tailscale ip -4` prints there). The browser warns about the certificate, because the controller's certificate is
self-signed. Before you continue, compare the fingerprint the browser shows with the one under **Settings →
Security and tokens → HTTPS certificate**. Leave **Reverse proxies to trust** empty.

### When Tailscale runs on another machine

If it runs on a router, NAS or other always-on machine at home, make that machine a
[subnet router](https://tailscale.com/docs/features/subnet-routers) for the controller's address alone
(here `192.0.2.10`), and approve the route in the admin console:

```sh
sudo tailscale set --advertise-routes=192.0.2.10/32
```

That machine needs IP forwarding turned on ([how](https://tailscale.com/docs/features/subnet-routers/how-to/setup)),
and Linux devices need `sudo tailscale set --accept-routes`. You then use the same address and certificate as at home.

## WireGuard

This runs WireGuard on a Linux controller itself. You need a public address or a dynamic DNS name for your home,
and UDP port 51820 forwarded on your router to the controller. In the examples the controller is `192.0.2.10` at
home and your home is `home.example.net`.

1. Install it on both ends (`sudo apt install wireguard` on Debian and Ubuntu; phones have the WireGuard app).
2. Make a key pair on each end. Private keys never leave the machine they were made on.

   ```sh
   umask 077
   wg genkey | tee private.key | wg pubkey > public.key
   ```

3. On the controller, `/etc/wireguard/wg0.conf`:

   ```ini
   [Interface]
   Address = 10.99.0.1/24
   ListenPort = 51820
   PrivateKey = <controller private key>

   # one block per device, each with its own address
   [Peer]
   PublicKey = <laptop public key>
   AllowedIPs = 10.99.0.2/32
   ```

   Then `sudo systemctl enable --now wg-quick@wg0`. If the controller has a firewall, allow UDP 51820 in, and TCP
   8443 on `wg0`.

4. On the laptop, `/etc/wireguard/wg0.conf` (or the same text imported into the WireGuard app):

   ```ini
   [Interface]
   Address = 10.99.0.2/32
   PrivateKey = <laptop private key>

   [Peer]
   PublicKey = <controller public key>
   Endpoint = home.example.net:51820
   AllowedIPs = 192.0.2.10/32
   PersistentKeepalive = 25
   ```

5. Bring it up (`sudo wg-quick up wg0`, or the switch in the app) and open `https://192.0.2.10:8443`, the same
   address as at home. Turn it off when you are home.

`AllowedIPs = 192.0.2.10/32` sends only traffic for the controller through the tunnel. If the network you are
visiting uses the same address for something else, change the home network's address range or use Tailscale.

WireGuard on a different home machine also works, but that machine then has to forward the traffic. Allow only the
controller's address and port 8443. If it rewrites the source address (masquerade), all your remote devices appear
to the controller as that one machine, and share its sign-in limits.

## Notifications and connectors

- Links in ntfy and webhook messages use the address an admin last had open, unless **Settings → Display and alerts →
  Notifications → Address used in links** is filled in. Fill it in with the address that works where you read them.
- The **Approve** and **Answer** buttons in ntfy messages open that address, so the phone needs the VPN on.
- Sign in to a [connector](chat-and-api.md) that uses OAuth from the address you set it up with. The return address
  is part of the sign-in.

## If it does not work

| What you see | Likely reason |
| --- | --- |
| The page does not load at all | The VPN is off on this device. With WireGuard, check `sudo wg show` for a recent handshake; with none, check the port forward and the `Endpoint` name |
| `502` from the Tailscale address | The controller is not running, or `serve` points at the wrong port |
| 403, "this request came from another web page" | A proxy of your own that does not pass on the address you typed: see [troubleshooting](troubleshooting.md) |
| "install downloads are limited to local network addresses" | You ran an Add node command from outside; do it at home |
| Blocked after wrong passwords, on a device that made none | **Reverse proxies to trust** is missing `127.0.0.1` |

To run a reverse proxy of your own instead, see
[Behind a reverse proxy](operations.md#sign-in-security-api-tokens-certificate-and-backups). Keep it reachable only
from your network or VPN.

## What has been tried

Tried on one Linux machine with separate network namespaces, using a userspace WireGuard and, for Tailscale, its
own client with a self-hosted stand-in for its servers (headscale):

- WireGuard on the controller and on a machine in front of it: sign-in, the session list, `outpost status` with a
  fingerprint.
- `tailscale serve` to the controller's self-signed port, over plain HTTP: sign-in, the refusal of another page's
  request, the live update stream, the trusted-proxy setting, a forged `X-Forwarded-For`, the lockout.
- Opening the controller's Tailscale address directly.

**Not tried:** the real Tailscale service, its HTTPS certificates and `serve` over HTTPS; a browser or phone over
either VPN; the phone apps; subnet routers; a real router and port forward; Windows and macOS; a controller that
uses Local-only mode while reached this way.
