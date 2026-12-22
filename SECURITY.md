# Security

Outpost is built for a **home or lab network that you control**. This page says what it assumes,
what it does to protect you, and what it does not do. Read it before exposing Outpost to anything
other than your own LAN.

## Threat model

**Assumptions (what Outpost trusts)**

- **A trusted LAN.** Every device on the network is assumed to be yours. Outpost is not meant to be
  put on the internet, on shared Wi-Fi or on a network with guests or untrusted devices.
- **One owner, and a few people you invite.** The first account is an administrator, chosen by you on
  first run. An administrator (or anyone holding an admin's full-access API token) can do everything the
  controller can do, including running commands on every exec-enabled node. You can add accounts for
  other people (roles *admin* and *user*, invite links): a plain user sees only their own chats, tasks,
  projects and Artifacts, and their commands run only on nodes that confine files. This is separation
  between people you trust to a degree, not a hostile multi-tenant service. How it is built and what it
  rests on: [docs/security.md](docs/security.md) and [docs/users.md](docs/users.md). The full threat model,
  with every boundary and the risks that are accepted, is [docs/threat-model.md](docs/threat-model.md).
- **The controller is trusted.** It holds the settings, the encrypted Claude/OpenRouter keys, node keys,
  task history and releases. Whoever controls the controller machine controls the cluster.
- **Nodes are disposable, low-privilege machines.** A node should run as an ordinary user (not root or
  SYSTEM) on a machine you can wipe. Nodes keep no job data after a job; they hold models, the agent
  binary and their own join state and TLS pin. A compromised node should cost you that machine, not the
  cluster. Do not put credentials or other valuable data on a node you enable command execution on.

**In scope** (we want to hear about these)

- Bypassing admin sign-in, sessions, API tokens or the sign-in lockout.
- A node or a device without a join code getting into the cluster, or impersonating the controller
  despite certificate pinning.
- A node acting beyond its role (reading other nodes' or tasks' data, or controlling the controller).
- Cross-site scripting, request forgery and similar flaws in the web UI, or ways around the browser
  hardening below.
- Path traversal or arbitrary file write through file transfer, attachments, uploads or archives.
- A tampered update being accepted by the update checks.
- Secrets showing up in logs, backups that are not encrypted, or the first-run setup screen being
  reachable from outside the LAN default.

**Out of scope**

- Attacks that need an already-hostile LAN, such as ARP or IP spoofing, or a rogue device on your
  network, against the old plain-text pooling mode (see the pooling section below).
- Anyone who already has admin access, root on the controller, or physical access to a machine.
- Commands run by an exec-enabled node doing what they were told to do. This is the product's job;
  see "Known limits" for what is and is not isolated.
- Flaws in llama.cpp, Go, Chromium or your operating system. Report those upstream.
- Denial of service from a device that is allowed to talk to the controller, and the self-signed
  certificate warning (you can install your own certificate in Settings).

## What Outpost does today

- **TLS everywhere between nodes and controller, with fingerprint pinning.** The controller makes a
  self-signed certificate; nodes pin its SHA-256 fingerprint when they join and refuse a different one.
  Changing the certificate is a deliberate step (Settings → HTTPS certificate, `outpost repin`).
- **Single-use join codes.** Adding a node needs a join code from the web UI. Codes are single use and
  expire; generating a new code cancels the previous unused one. After joining, a node authenticates with
  its own key.
- **First-run setup limited to the LAN.** The first admin password is chosen in the browser, and by
  default only from private/LAN addresses. Outpost never generates or logs a password. To allow setup from
  elsewhere you must opt in with `--setup-allow-from` (CIDRs, or `any`).
- **Sign-in protection.** Passwords are stored as PBKDF2 hashes. Ten failed sign-ins from one address
  in 15 minutes block that address for 15 minutes. Sessions are stored
  hashed; you can list and end them, and sign out everywhere. API tokens are shown once, stored hashed, and cannot manage tokens, sessions, the
  certificate or backups.
- **Browser hardening.** A strict `Content-Security-Policy` (no inline script or style), plus
  `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`,
  `Cross-Origin-Opener-Policy` and a restrictive `Permissions-Policy`. There is deliberately no HSTS
  because the certificate is self-signed by default.
- **Memory pooling is off by default.** llama.cpp's RPC protocol has no authentication or encryption of
  its own, so Outpost never exposes it. Between updated nodes the pool runs over TLS with a pinned
  certificate and a per-pool token. Only a helper that has not been updated falls back to a plain port
  behind a source-IP check, which is clear text and spoofable on a hostile network: update every node,
  or leave pooling off. A node that lends memory takes no commands unless its sandbox is strict.
- **Encrypted backups.** Backups are AES-256-GCM with a key derived from your passphrase (PBKDF2). The
  passphrase cannot be recovered.
- **Supply chain.** GitHub Actions in this repository are pinned to commit SHAs and kept current by
  Dependabot. Dependencies are vendored in `vendor/`. Releases are built by CI from `main`.
- **Update verification.** The controller fetches releases from this repository's GitHub releases and
  checks each file against the release's `SHA256SUMS`, that the checksums carry a valid Ed25519
  signature (`SHA256SUMS.sig`, made by the build workflow with a key that is not in the repository, checked
  against the public key built into the program), and that the file is an Outpost binary of the expected
  version. A stolen GitHub token or an edited release page is therefore not enough to get a binary
  installed. **Caveat:** anyone who can push to `main` gets their build signed, and a repository you point
  the update check at yourself is checked by checksum only. Keep **Install them automatically** off unless
  the GitHub account is locked down (hardware key or passkey 2FA, no stray write access). With it off, a
  person still presses the update button. Nodes also roll themselves back to the previous version if a
  fresh update cannot reconnect.

## Known limits

These are real gaps. Please do not treat them as fixed.

- **Node command execution is sandboxed on Linux only, and the sandbox is new and untested on the real cluster.**
  Linux nodes run exec jobs in a sandbox by default (Settings → Command sandbox, overridable per node):
  *basic* confines file access to the job folder with Landlock (kernel 5.13 or newer), scrubs the
  environment, drops all capabilities and limits file size; *strict* adds a network-off namespace (or Landlock
  TCP rules) unless a step downloads packages, and a seccomp deny list. It is defence in depth for
  semi-trusted code, not a multi-tenant sandbox: jobs still share the kernel, there is no memory or process
  cap yet (no cgroups), a job that runs as root keeps the node's uid, and a job can poison the files and the
  shared build cache of its own task. Kernels without Landlock get a reduced sandbox in *basic* (reported on
  the node card) and a refused job in *strict*. **Windows and macOS nodes run commands unsandboxed**, with the
  node's own rights, as before: use an ordinary user, enable exec only on machines you can wipe and keep
  valuables off them. The design for those platforms is not in this repository yet (roadmap row 70 only covers who may use unconfined nodes).
- **Text from outside is data, but a model can still be fooled.** Web pages, documents, git repositories
  and tool results can contain instructions. A model that read such text cannot start a task's plan or
  skip an action card on its own, but small local models follow injected text more readily than large
  ones, so keep **Always allow** for tools you would approve blindly anyway.
- **Binaries are not code-signed or notarized.** Windows SmartScreen and Defender may complain; macOS
  Gatekeeper may too. The release checksums are signed (see above), the programs are not. Verify
  downloads as described in [docs/BUILDING.md](docs/BUILDING.md), or build from source.
- **Pooling with a node that is not updated is clear text and IP-based** (see above).
- **Untested on real hardware.** Windows (service, Defender, updates), macOS, and many recent features
  have only run in the local test rig, so treat their security behaviour as unverified too.
- **Written by AI, reviewed by AI, no third-party audit.** The code is written with Claude Code, and the
  maintainers' own reviews (a full-repository review on 2026-12-05 and weekly scans) are the only ones so
  far; nobody outside the project has audited it. CI runs `govulncheck` on every pull request and weekly,
  which reports known vulnerabilities in the Go standard library and vendored modules and does not block
  a build.

## Hardening checklist for your install

1. Keep the controller and nodes on a private network; do not forward their ports from your router.
2. Choose a strong admin password at first run, and do it right after install.
3. Run nodes as a normal user, and enable command execution only where needed.
4. Leave memory pooling off unless you need it, and firewall the pool port from everything but the pool.
5. Leave automatic update install off unless your GitHub account is locked down.
6. Take encrypted backups and keep the passphrase somewhere safe.

## Reporting a vulnerability

Please report privately, not in a public issue.

Use **GitHub private vulnerability reporting**: on the repository, open the **Security** tab and choose
**Report a vulnerability**. The report stays private between you and the maintainer.

Include the version (Settings or the Updates tab), what you did, what you expected and what
happened. This is a small personal project maintained by one person, so there is no bounty or
guaranteed response time; the aim is to acknowledge reports within about a week and to fix
confirmed issues in the next release. Please give a reasonable time to fix before disclosing publicly.

## Supported versions

Only the latest release is supported. Every merge to `main` becomes a new release; update to get fixes.
