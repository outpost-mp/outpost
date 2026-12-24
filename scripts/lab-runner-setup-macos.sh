#!/bin/sh
# Sets up a Mac as the macOS lab runner for Gitea Actions (testing/LAB.md, "macOS lab runner").
# The same Mac should also be an Outpost node (Add node > macOS), because the macOS lab workflow
# (.gitea/workflows/lab-macos.yml) checks the node service installed on the runner itself.
#
# Run it from an administrator account, with sudo:
#
#   sudo sh scripts/lab-runner-setup-macos.sh --instance https://gitea.example.local --token-file ~/token
#
# Options:
#   --instance URL     Gitea address, with http:// or https:// (required on the first run)
#   --token-file FILE  file holding the runner registration token (or set GITEA_RUNNER_REGISTRATION_TOKEN and
#                      use sudo -E; a token on the command line would show in the process list, so it is not offered)
#   --name NAME        runner name shown in Gitea (default: lab-macos)
#   --labels LABELS    default: lab-macos:host (jobs run directly on this Mac, as the runner account)
#   --user NAME        the runner's own macOS account (default: gitea-runner); created if missing
#   --protect DIR      a folder the runner account must NOT be able to read (repeatable). The script stops if it can.
#                      Default: the Documents folder of the admin who ran sudo.
#   --version X.Y.Z    gitea-runner version (default below)
#   --binary FILE      use this gitea-runner binary instead of downloading one (you checked it yourself)
#   --update-tools     download Go and Node.js again even if the runner account already has them
#   GITEA_RUNNER_BASE_URL  download folder if the runner moves (default https://dl.gitea.com/gitea-runner;
#                      files are <base>/<version>/gitea-runner-<version>-darwin-<arch> and .sha256)
#
# What it does, and nothing else:
#   1. Creates a hidden STANDARD (not admin) account for the runner if it is missing: no password (nobody can
#      sign in to it), shell /usr/bin/false, home /Users/<name> readable only by itself, and a group of the same
#      name. An existing account of that name is used if it is not an admin.
#   2. Checks that this account cannot read the --protect folders (by default your Documents), so tokens kept
#      there stay out of reach of jobs. If it can, the script stops and says which folder to lock.
#   3. Downloads Go and Node.js (the checkout action needs Node) from go.dev and nodejs.org into the runner
#      account's own home, after checking each SHA-256. Nothing is installed system-wide. Git and Python 3 come
#      from Apple's Command Line Tools, which must already be installed (xcode-select --install).
#   4. Installs gitea-runner to /usr/local/bin after checking its SHA-256, registers it as the runner account
#      (only if not registered yet), and starts it as a LaunchDaemon (/Library/LaunchDaemons/local.gitea-runner.plist)
#      that runs as that account, starts at boot without anyone signed in, and restarts if it stops. A daemon
#      rather than a per-user LaunchAgent because macOS 15's Local Network privacy blocks agents from LAN hosts
#      without asking.
# Running it again is safe: finished steps are skipped. The registration token is never stored by this script.
# It does not change sleep settings; it warns if the Mac would sleep.
#
# Jobs run as the runner account without other isolation: only point this runner at a mirror you control.
# Nothing here assumes a particular network: addresses, names, labels, versions and download folder are options.
# Untested on a real Mac at the time of writing (only sh -n has seen it): read it before running it.
set -eu

VERSION=5.4.1
NAME=lab-macos
LABELS=lab-macos:host
RUSER=gitea-runner
INSTANCE=""
TOKEN_FILE=""
BINARY=""
PROTECT=""
UPDATE_TOOLS=0
BASE_URL=${GITEA_RUNNER_BASE_URL:-https://dl.gitea.com/gitea-runner}
PLIST_LABEL=local.gitea-runner
PLIST=/Library/LaunchDaemons/$PLIST_LABEL.plist
BIN=/usr/local/bin/gitea-runner
NL='
'

die() { echo "lab-runner-setup-macos: $*" >&2; exit 1; }
step() { printf '\n== %s\n' "$*"; }

while [ $# -gt 0 ]; do
  case "$1" in
    --instance) [ $# -ge 2 ] || die "--instance needs a value"; INSTANCE=$2; shift 2 ;;
    --token-file) [ $# -ge 2 ] || die "--token-file needs a value"; TOKEN_FILE=$2; shift 2 ;;
    --name) [ $# -ge 2 ] || die "--name needs a value"; NAME=$2; shift 2 ;;
    --labels) [ $# -ge 2 ] || die "--labels needs a value"; LABELS=$2; shift 2 ;;
    --user) [ $# -ge 2 ] || die "--user needs a value"; RUSER=$2; shift 2 ;;
    --protect) [ $# -ge 2 ] || die "--protect needs a value"; PROTECT="$PROTECT$2$NL"; shift 2 ;;
    --version) [ $# -ge 2 ] || die "--version needs a value"; VERSION=$2; shift 2 ;;
    --binary) [ $# -ge 2 ] || die "--binary needs a value"; BINARY=$2; shift 2 ;;
    --update-tools) UPDATE_TOOLS=1; shift ;;
    -h|--help) sed -n '2,44p' "$0"; exit 0 ;;
    *) die "unknown option: $1 (try --help)" ;;
  esac
done

[ "$(uname -s)" = Darwin ] || die "this script is for macOS; use scripts/lab-runner-setup.sh on Linux"
[ "$(id -u)" = 0 ] || die "run this with sudo (sudo sh $0 ...)"
case "$VERSION" in [0-9]*.[0-9]*.[0-9]*) ;; *) die "--version must look like 5.4.1" ;; esac
case "$NAME" in *[!A-Za-z0-9._-]*|"") die "--name may only use letters, digits, . _ -" ;; esac
case "$LABELS" in *[!A-Za-z0-9._:,/-]*|"") die "--labels has odd characters" ;; esac
case "$LABELS" in *ubuntu*|*macos-latest*|*windows-latest*) die "--labels must not include a GitHub runner label (the mirror would send this runner the GitHub workflows)" ;; esac
case "$RUSER" in *[!a-z0-9_-]*|""|-*) die "--user may only use lowercase letters, digits, _ and -" ;; esac
case "$(uname -m)" in
  arm64) ARCH=arm64 ;;
  x86_64) ARCH=amd64 ;;
  *) die "unsupported CPU: $(uname -m)" ;;
esac
GOARCH=$ARCH
NODEARCH=$(uname -m | sed 's/x86_64/x64/')

RHOME=/Users/$RUSER
RDIR=$RHOME/runner
TOOLS=$RHOME/tools
CONF=$RDIR/config.yaml

# ---- Command Line Tools (git, python3) -----------------------------------------------------------
step "Apple Command Line Tools (git, Python 3)"
if xcode-select -p >/dev/null 2>&1 && /usr/bin/git --version >/dev/null 2>&1 && /usr/bin/python3 -c 'pass' >/dev/null 2>&1; then
  echo "installed ($(/usr/bin/git --version), $(/usr/bin/python3 --version 2>&1))"
else
  die "Apple's Command Line Tools are missing: run 'xcode-select --install' as an admin, finish the dialog, then run this again"
fi
py() { /usr/bin/python3 -I "$@"; }

# ---- runner account ------------------------------------------------------------------------------
step "runner account $RUSER (standard, hidden, no password)"
is_admin() { dsmemberutil checkmembership -U "$1" -G admin 2>/dev/null | grep -q 'is a member'; }
if id "$RUSER" >/dev/null 2>&1; then
  is_admin "$RUSER" && die "$RUSER is an administrator: use a standard account (--user) or remove it from admin"
  RHOME=$(dscl . -read "/Users/$RUSER" NFSHomeDirectory 2>/dev/null | sed -n 's/^NFSHomeDirectory: //p')
  [ -n "$RHOME" ] && [ "$RHOME" != /var/empty ] || die "$RUSER has no home folder; give it one or pick another --user"
  RDIR=$RHOME/runner; TOOLS=$RHOME/tools; CONF=$RDIR/config.yaml
  echo "exists (standard account), home $RHOME"
else
  # A free id below 500 keeps it off the login window, like other service accounts; the same number for its group.
  RID=""
  i=450
  while [ $i -lt 500 ]; do
    if ! dscl . -search /Users UniqueID $i 2>/dev/null | grep -q . && ! dscl . -search /Groups PrimaryGroupID $i 2>/dev/null | grep -q .; then
      RID=$i; break
    fi
    i=$((i + 1))
  done
  [ -n "$RID" ] || die "no free user and group id between 450 and 499; create a standard account by hand and pass --user"
  dscl . -read "/Groups/$RUSER" >/dev/null 2>&1 || dseditgroup -o create -r "Gitea runner" -i "$RID" "$RUSER"
  GID=$(dscl . -read "/Groups/$RUSER" PrimaryGroupID | awk '{print $2}')
  dscl . -create "/Users/$RUSER"
  dscl . -create "/Users/$RUSER" UniqueID "$RID"
  dscl . -create "/Users/$RUSER" PrimaryGroupID "$GID"
  dscl . -create "/Users/$RUSER" RealName "Gitea runner"
  dscl . -create "/Users/$RUSER" UserShell /usr/bin/false
  dscl . -create "/Users/$RUSER" NFSHomeDirectory "$RHOME"
  dscl . -create "/Users/$RUSER" Password '*'
  dscl . -create "/Users/$RUSER" IsHidden 1
  is_admin "$RUSER" && die "the new account $RUSER is somehow an admin; stopping"
  echo "created $RUSER (uid $RID, group $RUSER), no password, not an admin"
fi
GROUP=$(id -gn "$RUSER")
mkdir -p "$RHOME"
chown "$RUSER:$GROUP" "$RHOME"
chmod 700 "$RHOME"
# Everything inside the runner's home is made, changed and run as the runner account, never as root: a job can put
# a link or another program there, and root would follow or run it when this script is run again.
as_runner() { (cd "$RHOME" && sudo -u "$RUSER" -H "$@"); }
as_runner /bin/mkdir -p "$RDIR/work" "$TOOLS" \
  || die "$RUSER cannot write in $RHOME (does it hold files of another account?); look at it, then run this again"

# ---- what the runner account must not read ---------------------------------------------------------
step "folders the runner account must not read"
if [ -z "$PROTECT" ] && [ -n "${SUDO_USER:-}" ] && [ "$SUDO_USER" != root ]; then
  AHOME=$(dscl . -read "/Users/$SUDO_USER" NFSHomeDirectory 2>/dev/null | sed -n 's/^NFSHomeDirectory: //p')
  [ -n "$AHOME" ] && PROTECT="$AHOME/Documents$NL"
fi
[ -n "$PROTECT" ] || echo "warning: nothing to check (run with sudo from your own account, or pass --protect DIR)"
BAD=""
OLDIFS=$IFS; IFS=$NL
for d in $PROTECT; do
  [ -n "$d" ] || continue
  if [ ! -e "$d" ]; then echo "warning: $d does not exist; skipped"; continue; fi
  if as_runner /bin/ls "$d" >/dev/null 2>&1 || as_runner /bin/test -r "$d" 2>/dev/null; then
    BAD="$BAD  $d$NL"
  else
    echo "ok: $RUSER cannot read $d"
  fi
done
IFS=$OLDIFS
if [ -n "$BAD" ]; then
  printf 'lab-runner-setup-macos: the runner account can read:\n%s' "$BAD" >&2
  die "lock them first (for example: chmod 700 FOLDER) and run this again; jobs from Gitea would see what is inside"
fi
if [ -n "${AHOME:-}" ] && as_runner /bin/ls "$AHOME" >/dev/null 2>&1; then
  echo "note: $RUSER can list the top of $AHOME (macOS's default for every account); Documents, Desktop and"
  echo "      Downloads are still closed. Run 'chmod 700 $AHOME' if you want the home folder closed too."
fi

# ---- Go and Node.js in the runner's home -----------------------------------------------------------
TMP=$(mktemp -d /tmp/gitea-runner-setup.XXXXXX)
trap 'rm -rf "$TMP"' EXIT
chmod 755 "$TMP"

step "Go (runner account only)"
if as_runner /bin/test -x "$TOOLS/go/bin/go" && [ $UPDATE_TOOLS = 0 ]; then
  echo "already there" # not run to show its version: a job may have replaced it, and this is an admin's terminal
else
  GOINFO=$(curl -fsSL 'https://go.dev/dl/?mode=json' | py -c '
import json, sys
arch = sys.argv[1]
rel = [r for r in json.load(sys.stdin) if r.get("stable")][0]
f = [f for f in rel["files"] if f["os"] == "darwin" and f["arch"] == arch and f["kind"] == "archive"][0]
print(f["filename"], f["sha256"])' "$GOARCH") || die "could not read the Go release list from go.dev"
  set -- $GOINFO
  curl -fsSL -o "$TMP/$1" "https://go.dev/dl/$1" || die "download failed: https://go.dev/dl/$1"
  [ "$(shasum -a 256 "$TMP/$1" | awk '{print $1}')" = "$2" ] || die "checksum does not match for $1: not installing"
  chmod 644 "$TMP/$1" # the runner account unpacks it
  as_runner /bin/rm -rf "$TOOLS/go"
  as_runner /usr/bin/tar -xzf "$TMP/$1" -C "$TOOLS"
  echo "installed $1"
fi

step "Node.js LTS (runner account only; the checkout action needs it)"
if as_runner /bin/test -x "$TOOLS/node/bin/node" && [ $UPDATE_TOOLS = 0 ]; then
  echo "already there"
else
  NV=$(curl -fsSL https://nodejs.org/dist/index.json | py -c '
import json, sys
want = "osx-" + sys.argv[1] + "-tar"
print([r for r in json.load(sys.stdin) if r.get("lts") and want in r.get("files", [])][0]["version"])' "$NODEARCH") \
    || die "could not read the Node.js release list from nodejs.org"
  NF=node-$NV-darwin-$NODEARCH.tar.gz
  curl -fsSL -o "$TMP/$NF" "https://nodejs.org/dist/$NV/$NF" || die "download failed: $NF"
  curl -fsSL -o "$TMP/SHASUMS256.txt" "https://nodejs.org/dist/$NV/SHASUMS256.txt" || die "checksum download failed for $NF"
  WANT=$(awk -v f="$NF" '$2 == f {print $1}' "$TMP/SHASUMS256.txt")
  [ -n "$WANT" ] && [ "$(shasum -a 256 "$TMP/$NF" | awk '{print $1}')" = "$WANT" ] || die "checksum does not match for $NF: not installing"
  chmod 644 "$TMP/$NF"
  as_runner /bin/rm -rf "$TOOLS/node" "$TOOLS/node-$NV-darwin-$NODEARCH"
  as_runner /usr/bin/tar -xzf "$TMP/$NF" -C "$TOOLS"
  as_runner /bin/mv "$TOOLS/node-$NV-darwin-$NODEARCH" "$TOOLS/node"
  echo "installed node $NV"
fi

# ---- gitea-runner binary -----------------------------------------------------------------------------
step "gitea-runner $VERSION"
if [ -n "$BINARY" ]; then
  [ -f "$BINARY" ] || die "cannot read $BINARY"
  install -m 0755 -o root -g wheel "$BINARY" "$BIN"
  echo "installed $BIN from $BINARY"
elif [ -x "$BIN" ] && "$BIN" --version 2>/dev/null | grep -qF "$VERSION"; then
  echo "already installed"
else
  F=gitea-runner-$VERSION-darwin-$ARCH
  U=$BASE_URL/$VERSION
  curl -fsSL -o "$TMP/$F" "$U/$F" || die "download failed: $U/$F (is --version right? --binary FILE uses one you downloaded)"
  curl -fsSL -o "$TMP/$F.sha256" "$U/$F.sha256" || die "checksum download failed: $U/$F.sha256"
  WANT=$(awk '{print $1; exit}' "$TMP/$F.sha256")
  [ "$(shasum -a 256 "$TMP/$F" | awk '{print $1}')" = "$WANT" ] || die "checksum does not match: not installing"
  mkdir -p /usr/local/bin
  install -m 0755 -o root -g wheel "$TMP/$F" "$BIN"
  echo "installed $BIN"
fi
"$BIN" --version >/dev/null 2>&1 || die "$BIN does not run on this Mac"

# ---- config ---------------------------------------------------------------------------------------------
step "config"
if ! as_runner /bin/test -f "$CONF"; then
  as_runner "$BIN" generate-config > "$TMP/config.yaml" 2>/dev/null || true
  if [ -s "$TMP/config.yaml" ]; then
    chmod 644 "$TMP/config.yaml"
    as_runner /usr/bin/install -m 0600 "$TMP/config.yaml" "$CONF"
  else
    as_runner "$BIN" config init -c "$CONF" >/dev/null 2>&1 \
      || die "could not create the runner config (this gitea-runner has neither 'generate-config' nor 'config init')"
  fi
fi
# Host jobs keep their folders under the runner folder (checked on every run, so a rerun repairs an older setup).
as_runner /usr/bin/python3 -I - "$CONF" "$RDIR/work" <<'EOF'
import re, sys
path, work = sys.argv[1], sys.argv[2]
text = open(path).read()
line = "workdir_parent: " + work
if re.search(r"(?m)^[ \t]+workdir_parent:.*$", text):
    new = re.sub(r"(?m)^([ \t]+)workdir_parent:.*$", lambda m: m.group(1) + line, text)
elif re.search(r"(?m)^host:[ \t]*$", text):
    new = re.sub(r"(?m)^host:[ \t]*$", "host:\n  " + line, text, count=1)
else:
    new = text.rstrip() + "\n\nhost:\n  " + line + "\n"
if new != text:
    open(path, "w").write(new)
    print("set host.workdir_parent to " + work)
else:
    print("host.workdir_parent is " + work)
EOF
as_runner /bin/chmod 600 "$CONF"
echo "config: $CONF"

# ---- registration ---------------------------------------------------------------------------------------
step "registration"
if as_runner /bin/test -f "$RDIR/.runner"; then
  echo "already registered ($RDIR/.runner exists); delete that file and the runner in Gitea to register again"
else
  [ -n "$INSTANCE" ] || die "--instance is needed to register (for example https://gitea.example.local)"
  case "$INSTANCE" in http://*|https://*) ;; *) die "--instance must start with http:// or https://" ;; esac
  TF=$TMP/token
  if [ -n "$TOKEN_FILE" ]; then
    [ -r "$TOKEN_FILE" ] || die "cannot read $TOKEN_FILE"
    tr -d '\r\n ' < "$TOKEN_FILE" > "$TF"
  elif [ -n "${GITEA_RUNNER_REGISTRATION_TOKEN:-}" ]; then
    printf '%s' "$GITEA_RUNNER_REGISTRATION_TOKEN" > "$TF"
  else
    die "give the registration token with --token-file FILE or GITEA_RUNNER_REGISTRATION_TOKEN (with sudo -E)"
  fi
  [ -s "$TF" ] || die "the token is empty"
  chown "$RUSER" "$TF"
  chmod 600 "$TF"
  # Run from the runner folder: the .runner file is written to the working directory.
  (cd "$RDIR" && sudo -u "$RUSER" -H "$BIN" register --no-interactive -c "$CONF" \
      --instance "$INSTANCE" --token-file "$TF" --name "$NAME" --labels "$LABELS") \
    || die "registration failed (check the address is reachable from this Mac and the token is current)"
  rm -f "$TF"
  as_runner /bin/test -f "$RDIR/.runner" || die "registration said OK but $RDIR/.runner is missing"
  as_runner /bin/chmod 600 "$RDIR/.runner"
fi

# ---- LaunchDaemon ----------------------------------------------------------------------------------------
step "LaunchDaemon $PLIST_LABEL (runs as $RUSER, at boot)"
cat > "$TMP/plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>$PLIST_LABEL</string>
  <key>ProgramArguments</key>
  <array><string>$BIN</string><string>daemon</string><string>--config</string><string>$CONF</string></array>
  <key>UserName</key><string>$RUSER</string>
  <key>GroupName</key><string>$GROUP</string>
  <key>WorkingDirectory</key><string>$RDIR</string>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key><string>$RHOME</string>
    <key>USER</key><string>$RUSER</string>
    <key>PATH</key><string>$TOOLS/go/bin:$TOOLS/node/bin:$RHOME/go/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>10</integer>
  <key>ProcessType</key><string>Standard</string>
  <key>StandardOutPath</key><string>$RDIR/runner.log</string>
  <key>StandardErrorPath</key><string>$RDIR/runner.log</string>
</dict>
</plist>
EOF
plutil -lint "$TMP/plist" >/dev/null || die "the LaunchDaemon file is not valid (plutil -lint)"
launchctl bootout "system/$PLIST_LABEL" 2>/dev/null || true
install -m 0644 -o root -g wheel "$TMP/plist" "$PLIST"
as_runner /bin/sh -c ': > "$1"' sh "$RDIR/runner.log"
launchctl enable "system/$PLIST_LABEL" 2>/dev/null || true
launchctl bootstrap system "$PLIST" || die "launchctl bootstrap failed; see $RDIR/runner.log"
sleep 10
launchctl print "system/$PLIST_LABEL" 2>/dev/null | grep -q 'state = running' \
  || die "the runner is not running; see $RDIR/runner.log and 'sudo launchctl print system/$PLIST_LABEL'"
as_runner /bin/cat "$RDIR/runner.log" > "$TMP/runner.log" 2>/dev/null || true
if grep -qiE 'no route to host|network is unreachable' "$TMP/runner.log"; then
  die "the runner cannot reach Gitea (see $RDIR/runner.log); if Gitea is on this network, check System Settings > Privacy & Security > Local Network"
fi
echo "running; log: $RDIR/runner.log"

# ---- sleep ----------------------------------------------------------------------------------------------
step "sleep"
S=$(pmset -g 2>/dev/null | awk '$1 == "sleep" {print $2; exit}')
if [ "${S:-1}" = 0 ]; then
  echo "system sleep is off"
else
  echo "warning: this Mac sleeps after ${S:-?} minutes, and a sleeping runner misses its jobs."
  echo "         Turn it off in System Settings > Energy (Prevent automatic sleeping), or: sudo pmset -a sleep 0"
fi

echo
echo "Done. The runner '$NAME' should show as Idle in Gitea (Site Administration, Actions, Runners for a global runner)."
echo "Next:"
echo "  1. Make sure this Mac is an Outpost node (Add node > macOS in the web UI)."
echo "  2. The macOS workflow uses the same mirror secrets as the Lab workflow: OUTPOST_LAB_URL, OUTPOST_LAB_TOKEN,"
echo "     OUTPOST_LAB_FINGERPRINT. Nothing more to add."
echo "  3. Delete the token file, then run Actions > Lab (macOS) > Run workflow."
echo "Keep this runner's labels as $LABELS: never give it ubuntu-24.04 or macos-latest."
