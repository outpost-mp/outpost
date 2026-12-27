#!/bin/sh
# Regenerates THIRD_PARTY_NOTICES.txt from vendor/ and bundled/. Run after `go mod vendor`.
set -e
cd "$(dirname "$0")/.."
out=THIRD_PARTY_NOTICES.txt
{
cat <<'H'
Outpost third-party notices
===========================

Outpost itself is licensed under the GNU Affero General Public License v3.0 (see LICENSE).
Outpost includes, or downloads and runs, the components below. Each is under its own licence,
and each licence is compatible with the AGPL-3.0. This is not legal advice.

H
for m in $(grep '^# ' vendor/modules.txt | awk '{print $2 "@" $3}'); do
  mod=${m%@*}; ver=${m#*@}
  echo "-------------------------------------------------------------------------------"
  echo "Go module $mod $ver (vendored in vendor/, compiled into the binary)"
  echo "-------------------------------------------------------------------------------"
  echo
  for f in vendor/$mod/LICENSE vendor/$mod/LICENSE.txt vendor/$mod/PATENTS; do
    [ -f "$f" ] || continue
    echo "[$(basename "$f")]"; echo; cat "$f"; echo
  done
done
cat <<'H'
-------------------------------------------------------------------------------
PDF reader (BSD-3-Clause; internal/pdf, compiled into the binary)
-------------------------------------------------------------------------------

internal/pdf began as a copy of https://github.com/ledongthuc/pdf, itself a copy of
https://github.com/rsc/pdf, and was changed a great deal since.

H
cat internal/pdf/LICENSE
echo
cat <<'H'
-------------------------------------------------------------------------------
Adobe character collection tables (BSD-3-Clause; internal/pdf/cidtables, compiled into the binary)
-------------------------------------------------------------------------------

Made by scripts/gen_cid_tables.go from the CMaps Adobe-CNS1-UCS2, Adobe-GB1-UCS2, Adobe-Japan1-UCS2 and
Adobe-Korea1-UCS2 (https://github.com/adobe-type-tools/mapping-resources-pdf).

H
cat internal/pdf/cidtables/LICENSE
echo
cat <<'H'
-------------------------------------------------------------------------------
libgomp.so.1 (GCC OpenMP runtime; bundled in Linux x86-64 builds, unmodified)
libatomic.so.1 (GCC atomic operations; bundled in Linux x86-64 and arm64 builds, unmodified)
-------------------------------------------------------------------------------

License: GPL-3.0-or-later WITH GCC-exception-3.1 (GCC Runtime Library Exception).
Taken unmodified from Debian's libgomp1 (gcc-14) and libatomic1 (gcc-12, 12.2.0-14+deb12u1) packages.
Corresponding source code: the GCC source package, obtainable with `apt source gcc` on Debian/Ubuntu,
or from https://gcc.gnu.org/ , https://sources.debian.org/src/gcc-14/ and
https://sources.debian.org/src/gcc-12/ . Outpost writes these libraries to disk only on machines
that lack them; only llama.cpp loads libgomp and only Node.js loads libatomic. The Debian copyright file follows.

H
cat bundled/LICENSE-libgomp.txt
echo
cat <<'H'
-------------------------------------------------------------------------------
Mermaid 12.4.1 (MIT; bundled as preview/mermaid.min.js.gz, compiled into the binary)
-------------------------------------------------------------------------------

The live-preview frame draws Mermaid diagrams with the official minified build from
https://github.com/mermaid-js/mermaid (npm package mermaid, dist/mermaid.min.js). That build
bundles Mermaid's own runtime dependencies: @braintree/sanitize-url, @iconify/utils,
@mermaid-js/parser, @upsetjs/venn.js, chevrotain, cytoscape, cytoscape-cose-bilkent,
cytoscape-fcose, d3, d3-sankey, dagre-d3-es, dayjs, DOMPurify, elkjs, es-toolkit, KaTeX, khroma,
marked, roughjs, stylis and ts-dedent, each under a permissive licence (MIT, ISC, BSD-3-Clause,
Apache-2.0, or Apache-2.0 / MPL-2.0 at the user's choice for DOMPurify), except elkjs, which is
EPL-2.0 OR GPL-3.0-or-later and is used here under GPL-3.0-or-later (source:
https://github.com/kieler/elkjs). Their licence texts come with their npm packages; DOMPurify's
notice is kept in the bundle. Mermaid's own third-party notice (code ported from Pele, MIT)
follows its licence.

[LICENSE]

H
cat bundled/LICENSE-mermaid.txt
echo
cat bundled/NOTICES-mermaid.txt
echo
cat <<'H'
-------------------------------------------------------------------------------
llama.cpp (MIT; downloaded and run by nodes, not part of the Outpost binary)
-------------------------------------------------------------------------------

Outpost downloads official llama.cpp release builds from https://github.com/ggml-org/llama.cpp
and runs them as separate programs (llama-server, rpc-server). Source: that repository.

H
cat bundled/LICENSE-llama.cpp.txt
} > "$out.new"
mv "$out.new" "$out"
