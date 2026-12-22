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
export PIP_CACHE_DIR="$d/pipcache"

# A machine without the python3-venv package has no ensurepip: make the venv without pip and fetch pip instead.
# A half-made venv from an earlier failed run is removed first.
if [ ! -x "$d/venv/bin/pip" ]; then
  rm -rf "$d/venv"
  python3 -m venv "$d/venv" 2>/dev/null || {
    rm -rf "$d/venv"; python3 -m venv --without-pip "$d/venv"
    url_sum=$(python3 -c 'import json,urllib.request;u=json.load(urllib.request.urlopen("https://pypi.org/pypi/pip/json"))["urls"];x=[x for x in u if x["packagetype"]=="bdist_wheel"][0];print(x["url"],x["digests"]["sha256"])')
    url=${url_sum% *}
    whl="$d/${url##*/}"
    curl -fsSL "$url" -o "$whl"
    echo "${url_sum#* }  $whl" | sha256sum -c -
    "$d/venv/bin/python" "$whl/pip" install -q "$whl"
  }
fi
py="$d/venv/bin/python"
"$py" -m pip install -q playwright==1.63.0
export PLAYWRIGHT_BROWSERS_PATH="$d/browsers"
"$py" -m playwright install chromium

# Ask Playwright which packages are missing here and unpack them in the folder. APT_CONFIG gives apt its own package
# lists and cache, so neither root nor the machine's apt state is touched. Any step that fails stops the script.
root="$d/sysroot"
if [ ! -e "$root/.done" ] && command -v apt-get >/dev/null; then
  rm -rf "$root" "$d/apt"
  mkdir -p "$root" "$d/apt/lists/partial" "$d/apt/cache/archives/partial" "$d/apt/debs"
  printf 'Dir::State::lists "%s";\nDir::Cache "%s";\nDebug::NoLocking "1";\n' "$d/apt/lists" "$d/apt/cache" > "$d/apt/apt.conf"
  export APT_CONFIG="$d/apt/apt.conf"
  apt-get -q update
  # It lists every package needed, one per line and indented, and exits 1 when any is missing.
  "$py" -m playwright install-deps --dry-run chromium > "$d/apt/deps.txt" 2>&1 || true
  if ! grep -q "All system dependencies are installed" "$d/apt/deps.txt"; then
    # Headless Chromium needs no X server.
    want=$(sed -n 's/^  \([a-z0-9][a-z0-9.+-]*\)$/\1/p' "$d/apt/deps.txt" | grep -v '^xvfb$' || true)
    if [ -z "$want" ]; then
      echo "cannot tell which system packages Chromium needs:"; cat "$d/apt/deps.txt"; exit 1
    fi
    # shellcheck disable=SC2086  # one word per package
    (cd "$d/apt/debs" && apt-get -q download $want)
    for f in "$d"/apt/debs/*.deb; do dpkg-deb -x "$f" "$root"; done
    touch "$root/.done"
  fi
  rm -rf "$d/apt"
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
