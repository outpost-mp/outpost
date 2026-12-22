#!/bin/sh
# Gets Playwright and Chromium ready for testing/lab_uipass.py in one folder, without root and without installing
# anything on the machine: a venv, the browser, and the system libraries and fonts Chromium needs, unpacked from
# the distribution's own signed packages (Debian or Ubuntu). Deleting the folder undoes all of it.
#
#   sh testing/lab_uipass_setup.sh [folder]     # default ~/.cache/outpost-uipass
#
# Prints the environment lab_uipass.py needs as NAME=value lines on stdout; everything else goes to stderr.
set -eu
d="${1:-$HOME/.cache/outpost-uipass}"
mkdir -p "$d"
exec 3>&1 1>&2

# A machine without the python3-venv package has no ensurepip: make the venv without pip and fetch pip instead.
# A half-made venv from an earlier failed run is removed first.
if [ ! -x "$d/venv/bin/pip" ]; then
  rm -rf "$d/venv"
  python3 -m venv "$d/venv" 2>/dev/null || {
    rm -rf "$d/venv"; python3 -m venv --without-pip "$d/venv"
    url=$(python3 -c 'import json,urllib.request;u=json.load(urllib.request.urlopen("https://pypi.org/pypi/pip/json"))["urls"];print([x["url"] for x in u if x["packagetype"]=="bdist_wheel"][0])')
    whl="$d/${url##*/}"
    curl -fsSL "$url" -o "$whl"
    "$d/venv/bin/python" "$whl/pip" install -q "$whl"
  }
fi
py="$d/venv/bin/python"
"$py" -m pip install -q playwright==1.63.0
export PLAYWRIGHT_BROWSERS_PATH="$d/browsers"
"$py" -m playwright install chromium

# Ask Playwright which packages are missing here, let apt work out what those need, and unpack them in the folder.
root="$d/sysroot"
if [ ! -e "$root/.done" ] && command -v apt-get >/dev/null; then
  # It lists them one per line, indented, and exits 1 when any is missing. Headless Chromium needs no X server.
  want=$("$py" -m playwright install-deps --dry-run chromium | sed -n 's/^  \([a-z0-9][a-z0-9.+-]*\)$/\1/p' | grep -v '^xvfb$' || true)
  if [ -n "$want" ]; then
    rm -rf "$root" "$d/apt"
    mkdir -p "$root" "$d/apt/lists/partial" "$d/apt/cache/archives/partial" "$d/apt/debs"
    # Its own package lists and cache, so neither root nor the machine's apt state is touched.
    apt() { apt-get -q -o Dir::State::lists="$d/apt/lists" -o Dir::Cache="$d/apt/cache" -o Debug::NoLocking=1 "$@"; }
    apt update
    # shellcheck disable=SC2086  # one word per package
    pkgs=$(apt install -s --no-install-recommends $want | sed -n 's/^Inst \([^ ]*\).*/\1/p')
    # shellcheck disable=SC2086
    [ -z "$pkgs" ] || (cd "$d/apt/debs" && apt download $pkgs)
    for f in "$d"/apt/debs/*.deb; do [ ! -e "$f" ] || dpkg-deb -x "$f" "$root"; done
    rm -rf "$d/apt"
    touch "$root/.done"
  fi
fi

{
  echo "OUTPOST_UIPASS_PYTHON=$py"
  echo "PLAYWRIGHT_BROWSERS_PATH=$d/browsers"
  if [ -e "$root/.done" ]; then
    libs=$(find "$root" -name '*.so*' -exec dirname {} \; | sort -u | paste -sd: -)
    printf '<?xml version="1.0"?>\n<!DOCTYPE fontconfig SYSTEM "fonts.dtd">\n<fontconfig><dir>%s/usr/share/fonts</dir><dir>/usr/share/fonts</dir><cachedir>%s/fontcache</cachedir></fontconfig>\n' "$root" "$d" > "$d/fonts.conf"
    echo "OUTPOST_UIPASS_LIBS=$libs"
    echo "OUTPOST_UIPASS_FONTS=$d/fonts.conf"
  fi
} >&3
