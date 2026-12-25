#!/bin/sh
# A memory pool of three nodes (a main node and two helpers, all on this machine) with the newest real llama.cpp and a
# small real model: it must load, pass the pool test and answer a chat. The nightly run does this (.github/workflows/e2e.yml),
# so that a llama.cpp release that breaks pooling is known before anybody's nodes get it. No browser, no key; Linux x64.
#
#   sh testing/e2e/realpool.sh              downloads llama.cpp and the model (about 120 MB) into a folder of its own
#   REALPOOL_LLAMA=<folder with llama-server and ggml-rpc-server> REALPOOL_MODEL=<file.gguf>   use these instead
#   REALPOOL_HELPERS=2                      how many helpers
set -eu
HERE=$(cd "$(dirname "$0")" && pwd)
DIR=$(mktemp -d)
# a pinned file: a model that changes would look like a fault of llama.cpp
MODEL_URL=https://huggingface.co/bartowski/SmolLM2-135M-Instruct-GGUF/resolve/09816acd5d99df7be770d85ea30822623dab342c/SmolLM2-135M-Instruct-Q4_K_M.gguf
MODEL_SHA=2e8040ceae7815abe0dcb3540b9995eaa1fa0d2ca9e797d0a635ae4433c68c2d
get() { curl -fsSL --retry 4 --retry-delay 5 --retry-all-errors "$@"; }
done_with() {
	sh "$HERE/run.sh" down >/dev/null 2>&1 || true
	rm -rf "$DIR"
}
trap done_with EXIT

LLAMA=${REALPOOL_LLAMA:-}
if [ -z "$LLAMA" ]; then
	if [ -n "${GITHUB_TOKEN:-}" ]; then set -- -H "Authorization: Bearer $GITHUB_TOKEN"; else set --; fi # without one the lookup is limited by address, which runners share
	# not every release has its files yet: the newest one that has this machine's
	get "$@" "https://api.github.com/repos/ggml-org/llama.cpp/releases?per_page=10" >"$DIR/releases.json"
	URL=$(python3 -c 'import json, sys
for r in json.load(open(sys.argv[1])):
    for a in r["assets"]:
        if a["name"] == "llama-" + r["tag_name"] + "-bin-ubuntu-x64.tar.gz":
            print(a["browser_download_url"]); sys.exit()
sys.exit("no llama.cpp release with a file for Linux x64")' "$DIR/releases.json")
	echo "llama.cpp: $URL"
	mkdir "$DIR/llama"
	get "$URL" | tar xz -C "$DIR/llama"
	LLAMA=$(dirname "$(find "$DIR/llama" -name llama-server | head -n 1)")
fi
MODEL=${REALPOOL_MODEL:-}
if [ -z "$MODEL" ]; then
	MODEL=$DIR/model.gguf
	get -o "$MODEL" "$MODEL_URL"
	echo "$MODEL_SHA  $MODEL" | sha256sum -c -
fi

OUTPOST_E2E_LLAMA=$LLAMA OUTPOST_E2E_MODEL=$MODEL sh "$HERE/run.sh" up
HELPERS=${REALPOOL_HELPERS:-2} POOL_CTX=8192 OUTPOST_E2E_DIR=$HERE/run python3 "$HERE/bigpool.py"
# the model is ready only after its test, and the main node says so
grep "the pool answered both test questions" "$HERE/run/node.log"
