# Building and verifying Outpost

Moved out of the README; the README and user guide link here.

## Verifying downloads and unsigned binaries

Outpost's release binaries are **not code-signed** (no Windows or Apple certificate); only the release
checksums are signed. What that means in practice:

- **Windows** shows a SmartScreen warning ("Windows protected your PC") for an unsigned exe that was
  downloaded from the internet. Choose **More info → Run anyway**, or right-click the file →
  Properties → **Unblock**. Defender may also flag it (see the Defender note under Install in [Installing and first run](install.md)).
- **macOS** Gatekeeper blocks an unsigned binary that came from a browser. Clear the quarantine flag
  with `xattr -d com.apple.quarantine outpost-darwin-arm64` or right-click → Open.
- **Anyone can rebuild Outpost**, so a binary is only as trustworthy as where you got it. Download from
  this repository's GitHub Releases page and check it against the `SHA256SUMS` file published with
  the same release:

```bash
grep outpost-linux-amd64 SHA256SUMS | sha256sum -c     # Linux ("OK" means it matches)
grep outpost-darwin-arm64 SHA256SUMS | shasum -a 256 -c  # macOS
```
```powershell
(Get-FileHash .\outpost-windows-amd64.exe -Algorithm SHA256).Hash   # compare with the line in SHA256SUMS
```

A matching hash proves the file is the one published with the release. To also prove who published
it, check the signature on `SHA256SUMS`: each release carries `SHA256SUMS.sig`, an Ed25519 signature
made by the build workflow with a key that is not in the repository. The matching public key is built
into every controller (`releaseSigningKey` in `cmd/outpost/release_sign.go`) and is the one below; the
in-app update checks it for you. By hand, with OpenSSL 3:

```bash
(printf '\x30\x2a\x30\x05\x06\x03\x2b\x65\x70\x03\x21\x00'; echo 'D3uH2zcCT/GP+fE9GGHMKG20mTBMltSmYWKusUF6ZAA=' | base64 -d) > pub.der
openssl pkey -pubin -inform DER -in pub.der -out pub.pem
base64 -d SHA256SUMS.sig > sig.bin
openssl pkeyutl -verify -pubin -inkey pub.pem -rawin -in SHA256SUMS -sigfile sig.bin   # "Signature Verified Successfully"
```

The private key is an environment secret (`OUTPOST_SIGNING_KEY` in the `release` environment, deployment
branches limited to `main`), and `build.yml` runs only on `main`. It has two jobs: `build` runs the commit's own code
(vet, tests, `build.sh`) with no environment and no secrets, and ends by making a **draft** release `v<version>`; `sign`
(environment `release`) checks out only the signing scripts, runs no Go, build or tests, makes `SHA256SUMS` itself over the
binaries and `catalog.json` it downloads from the draft, signs it and publishes the draft. A draft left by a failed run is
replaced by the next run. `TestSigningKeyOnlyInReleaseJob` and `TestBuildJobHasNoSecrets` guard this. If you build releases from
a fork, create the environment and add your own key the same way; a repository-wide secret can be read by a workflow
on any branch.

After each stable release the workflow **Release check** (`.github/check-release.sh`) downloads it as anyone would, checks the
signature, the checksums and the version in all five programs, and lists at the end of its log what is still only on `dev`, changes
that speak of security first. Before a release goes out by hand, start **Drill round** with the full sha of the commit: crashes, power
cuts, random cluster actions, upgrades and rollbacks from the newest three releases, mixed versions and releases that crash, side by
side on GitHub's machines. `gh api -X POST repos/<owner>/<repo>/actions/workflows/drills.yml/dispatches -f ref=main -f 'inputs[commit]=<full sha>'`

The same key signs the compatible llama.cpp builds (`llama-compat.yml`, `SHA256SUMS` and `SHA256SUMS.sig` next to the
archives of each `llama-compat-<tag>` release). Its `publish` job signs only the archives that the same run built: the
`upload` job hands it their checksums and the draft's id, and `.github/sign-llama-compat.sh` refuses a draft that holds
anything else. Nothing signs a release that exists already; to sign an older one, build it again (run the workflow by
hand with its tag and **force**).

**The container image.** `container.yml` runs after `build.yml` on `main` (or by hand with a version). It downloads the two Linux programs of the
release, checks them against `SHA256SUMS.sig` (`.github/release-programs.sh`), builds `container/Dockerfile` on an amd64 and an arm64 machine, runs
`testing/container_test.py` and pushes `ghcr.io/outpost-mp/outpost:<version>` and `:latest`. It holds no key, only the workflow's own token. The first push
makes the package private: make it public once in the package's settings on GitHub. To build an image yourself:
`CGO_ENABLED=0 go build -o image/outpost-linux-amd64 ./cmd/outpost && docker build -t outpost -f container/Dockerfile image`.

**Two informational checks in CI.** `gosec` (`.github/gosec-new.sh`) warns, on a green job, about findings on the lines a change adds. `secrets`
(`.github/secret-scan.sh`) runs gitleaks over the whole history and prints where, never what; add a made-up test value to
`.gitleaks.toml`, and revoke a real one first. Neither holds back a merge or a promotion. The weekly **llama.cpp watch**
workflow opens one issue for each thing Outpost is waiting for in llama.cpp.

**A failed release build** is run again once by the workflow **Retry failed release build** (`.github/retry-release.sh`),
while `main` is still at that commit; a failed build runs again with its tests, so only one that passes them is published. A second failure
stays red. To try later, run **Build binaries** on `main` by hand.

**Promotion and the lab.** `promote.yml` does not require the lab unless the repository variable
`OUTPOST_REQUIRE_LAB` is `true`. To use it, put the secret `OUTPOST_GITHUB_STATUS_TOKEN` (a fine-grained GitHub token for this
repository only, "Commit statuses: Read and write") on the lab's Gitea. The lab then marks a dev build's commit `lab/features`
after its read-only run (nightly or by hand, on the build the lab controller runs at that time) and `lab/update` after a run that includes the `update` stage
(`testing/lab_status.py`). With the variable on, a commit is promoted when either is `success` and `lab/features` did not fail
on it; a commit the lab has not run on waits, and the nightly run promotes the newest commit that passed. The Promote
workflow's `skip_lab` input overrides it.
With the variable unset or `false`, each promotion only *reports* the lab's status for the dev commit in its run
summary and is never blocked, so the lab test can be run before promotions for a while to see how it works. Only an update
stage started by hand (Run workflow with the stage `update` and a spare node, controller on the dev build) posts the status;
the nightly lab run does not.

**Nightly promotion with workflow changes.** The workflow token cannot push workflow files, so by default a `dev` that changes
one needs a hand promotion. To let the nightly run do it, create the environment `promote` (deployment branches: `main` only)
holding the secret `OUTPOST_PROMOTE_TOKEN`: a fine-grained token for this repository only with Contents and Workflows
read and write. The push is a fast-forward (it fails rather than merge), starts the release build by itself, and `dev` never
needs `main` merged back. Anything under `.github/` (workflows, scripts, actions) still waits for a person, because such a change could carry code
that reads the signing key (meanwhile the nightly run promotes the newest ready commit from before that change): read the diff, then start **Promote** by hand with `allow_sensitive` ticked and `commit` set to the full sha you read (it promotes that commit and nothing newer; no pull request,
no merge commit). Untick "Allow administrators to bypass configured protection rules" on the `promote` environment. Without the secret nothing changes from before.

If the key above ever differs from `release_sign.go` in the source you trust, believe the source. The
signature does not cover someone who can push to `main`, and the programs themselves stay unsigned.
If you would rather not trust a download at all, **build from source** (below) and compare or just
use your own build.

## Build from source

You need **Go 1.27.5 or newer** (the `go` line in `go.mod`) and nothing else. There is no cgo, and every
dependency is committed in `vendor/`, so the build needs no network after Go itself is installed (the
scripts turn off module and toolchain downloads on purpose). Get the source with `git clone` or from the
release zip.

**Linux and macOS** (plain `sh`; works with macOS's bash 3.2 and BSD tools):

```bash
sh build.sh current      # just this machine's platform
sh build.sh all          # all five platforms (the default with no argument)
sh build.sh linux-arm64  # one platform: linux-amd64 linux-arm64 darwin-amd64 darwin-arm64 windows-amd64
sh build.sh all ~/out    # optional second argument: where to put the output
```

**Windows** (PowerShell 5.1 or newer; no `sh`, zip tool or signing tool needed):

```powershell
.\build.ps1                      # this machine (windows-amd64)
.\build.ps1 all -Zip             # all five platforms, plus outpost-<version>.zip
.\build.ps1 linux-arm64 -OutDir C:\out
powershell -ExecutionPolicy Bypass -File .\build.ps1    # if scripts are blocked; for a downloaded copy also run Unblock-File .\build.ps1
```

Both scripts check the Go version first and stop with a clear message if Go is missing or too old,
build with `CGO_ENABLED=0 -trimpath`, and print the SHA-256 of every binary.

**Where the output goes:** `../dist/outpost-<version>/bin/` (next to your checkout) unless you name a
directory. Files are named `outpost-<os>-<arch>` (`.exe` on Windows), the same names the Nodes page's update Details
expects. To build without the scripts: `CGO_ENABLED=0 go build -trimpath -o outpost ./cmd/outpost`

**Versions.** The binary's version is the base `const Version` in `cmd/outpost/proto.go`. For releases, CI stamps the
next patch (or, after patch 19, minor) version over it at build time and commits nothing, so a plain local build reports the base
(`1.0.0`), not the release number. To stamp your own number, set `OUTPOST_VERSION` (or `-Version` in
PowerShell); `cmd/outpost/proto.go` is put back afterwards, so your checkout stays clean:

```bash
OUTPOST_VERSION=0.8.20 sh build.sh current
```
```powershell
.\build.ps1 -Version 0.8.20
```

**Check what you built:** run `outpost version` (for example `./outpost-linux-amd64 version` prints
`Outpost 0.8.20 linux/amd64`) and compare the hash the script printed.

**Official release versus your build.** Both are unsigned. The builds are reproducible: with the same
Go version, the same source and the same stamped version, two builds on the same machine gave
byte-identical binaries for all five platforms (`-trimpath` removes paths and `-buildid=` removes
Go's random build id). That was checked on Linux with Go 1.24.7 (before the 1.26.x upgrade); it was not checked across different
operating systems or Go versions, and a different Go version will give different bytes. The Windows exe
also contains version info made by `llvm-rc`/`llvm-cvtres`. The scripts regenerate it when those tools
are installed; without them the committed resource file is used, so a Windows exe built without them
will not match the official hash even from identical source. So: Linux and macOS binaries can be
matched against the release hashes if you use the same Go version and version number; Windows
binaries usually will not.

**Installing a self-built binary.** Updating through the update bar on the **Nodes** page works the same as for a release:
open its **Details** and drop your `outpost-<os>-<arch>` files on the page. The version must be **higher** than the one running,
so build with an `OUTPOST_VERSION` above it (or bump the base for a deliberate release); an equal or lower
version is ignored. To install fresh on a machine, copy the binary there and use the `install` command
as in the Install section.

Signing is optional and off by default: `build.sh` signs the Windows exe only if `OUTPOST_SIGN_PFX`
(needs `osslsigncode`) or `OUTPOST_SIGN_CMD` is set, and `build.ps1` only if `OUTPOST_SIGN_CMD` is set
(`{exe}` stands for the file). Without them the exe is left unsigned.

## Updating from a fork or a private repository

If you build Outpost yourself from a fork, point the controller at it under **Settings → Updates → Updates from
a git host → Repository to trust for updates**. Your fork's workflow must publish a release with the five
binaries and a `SHA256SUMS` file, as this repository's does. For a private fork, create a fine-grained
personal access token limited to that repository with read-only *Contents* access and paste it into the
same section; the user guide ("Updating") has the steps.
