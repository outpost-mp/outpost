#!/bin/sh
# One entry point for every automatic check. Run it from anywhere.
#
#   sh testing/run_all.sh          same as "fast"
#   sh testing/run_all.sh fast     gofmt check, go vet, unit tests, JavaScript syntax check, cross-build of all five platforms
#   sh testing/run_all.sh test     only the unit tests, cmd/outpost's in several processes at once (testing/split_test.sh)
#   sh testing/run_all.sh race     unit tests with the race detector (needs gcc for cgo); RACE_PART=1/2, 2/2 or rest runs
#                                  one part of them, as CI does on three machines
#   sh testing/run_all.sh e2e      starts the local rig, runs the browser scripts, stops the rig; E2E_PART=1/2 or 2/2
#                                  runs every other script, as the nightly run does on two machines
#   sh testing/run_all.sh perf     the controller under 10 to 1,000 simulated nodes, and with years of data (cmd/outpost/perf_*_test.go, about a minute)
#   sh testing/run_all.sh late     unit tests whose work goes on after they have ended (testing/late_writes.sh, about 3 minutes)
#   sh testing/run_all.sh fuzz     every Go fuzz test for FUZZ_SECONDS each (default 30): broken files, model headers, node messages, API bodies
#   sh testing/run_all.sh all      fast, then race, then e2e
#
# CI runs "fast" and "race" (.github/workflows/ci.yml). "e2e" needs Python Playwright
# and Chromium (see testing/README.md); it stops with an error if they are missing
# rather than skipping, so a green run always means the scripts ran.
# E2E_FULL=1 adds every other browser script and the slow ones (flow.py, soak.py, chaos.py, askrestart.py, crash.py, drill.py, damage.py, move.py, robot.py, leaks.py).
set -eu
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

step() { printf '\n== %s\n' "$*"; }

# gotest [-race] [part]: every Go test. cmd/outpost has most of them and goes through split_test.sh, several processes
# at once; the other packages run the usual way. With a part, 1/2 is every other test of cmd/outpost, 2/2 the ones
# between, and "rest" the other packages.
gotest() {
	flag=""
	if [ "${1:-}" = -race ]; then flag=-race; shift; export CGO_ENABLED=1; fi
	part=${1:-}
	others=$(go list ./...) || return 1
	others=$(printf '%s\n' "$others" | grep -v '/cmd/outpost$')
	bad=0
	if [ "$part" != rest ]; then
		SPLIT_SHARD=${part:-1/1} sh testing/split_test.sh $flag ./cmd/outpost || bad=1
	fi
	case "$part" in
	"" | rest)
		# shellcheck disable=SC2086 # a list of packages
		go test $flag -timeout 15m $others || bad=1 ;;
	esac
	return "$bad"
}

fast() {
	step "gofmt"
	unformatted=$(gofmt -l cmd internal transfer ./*.go)
	if [ -n "$unformatted" ]; then
		echo "these files need gofmt -w:" >&2
		echo "$unformatted" >&2
		exit 1
	fi
	step "go vet"
	go vet ./...
	go vet -tags perf ./cmd/outpost # keeps the many-nodes perf test compiling
	GOOS=windows go vet ./... # keeps the Windows code and the tests compiling for Windows
	step "go test"
	gotest
	if [ "${GITHUB_ACTIONS:-}" = true ]; then # changes a kernel setting, so only on a throwaway machine
		step "attack tests of the sealed space (testing/sealed.sh)"
		sh testing/sealed.sh
	fi
	step "lab scripts (testing/lab_unit_test.py)"
	python3 testing/lab_unit_test.py
	if [ -n "${SKIP_JS:-}" ] && ! command -v node >/dev/null 2>&1; then
		step "JavaScript checks SKIPPED: this machine has no Node.js"
	else
		step "JavaScript syntax (node --check)"
		for f in web/*.js; do
			echo "check $f"
			node --check "$f"
		done
		step "JavaScript unit tests"
		node testing/js/markdown_test.js
		node testing/js/nodefilter_test.js
		node testing/js/nodedrawer_test.js
		node testing/js/api_test.js
	fi
	step "cross-build all platforms"
	# All five at once (they share the build cache); any failure fails the step.
	pids=""
	for t in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
		echo "build $t"
		CGO_ENABLED=0 GOOS=${t%/*} GOARCH=${t#*/} go build -o /dev/null ./cmd/outpost &
		pids="$pids $!"
	done
	failed=0
	for p in $pids; do wait "$p" || failed=1; done
	[ "$failed" = 0 ] || { echo "a cross-build failed" >&2; exit 1; }
}

perf() {
	step "controller with many simulated nodes (go test -tags perf)"
	OUTPOST_PERF_NODES="${OUTPOST_PERF_NODES:-10,50,100,200,1000}" go test -tags perf -count=1 -timeout 20m -run TestControllerUnderManyNodes -v ./cmd/outpost
	step "controller with years of data (go test -tags perf)"
	go test -tags perf -count=1 -timeout 10m -run TestControllerWithYearsOfData -v ./cmd/outpost
	step "a very big Artifacts folder and a very big project (go test -tags perf)"
	go test -tags perf -count=1 -timeout 10m -run 'TestPerfStash|TestPerfBigProject' -v ./cmd/outpost
	step "what an unused cluster uses (testing/idle_use.py)"
	python3 testing/idle_use.py
	late # here because the nightly run does "perf": too slow for every pull request
}

late() {
	step "tests that write after they have ended (testing/late_writes.sh)"
	sh testing/late_writes.sh
}

# fuzz runs every Go fuzz test in turn (go test can only fuzz one at a time). A failure stops the run; go
# writes the input that failed to that package's testdata/fuzz/<test>/ folder: commit it with the fix, and
# every later "go test" runs it again.
fuzz() {
	secs="${FUZZ_SECONDS:-30}"
	rc=0
	pkgs=$(go list ./cmd/... ./internal/... ./transfer/...) || return 1
	for pkg in $pkgs; do
		# its own status is checked: a package that does not compile must fail the step, not fuzz nothing
		list=$(go test -list '^Fuzz' "$pkg") || { echo "fuzz: listing the fuzz tests of $pkg failed" >&2; rc=1; continue; }
		for name in $(printf '%s\n' "$list" | grep '^Fuzz' || true); do
			step "fuzz $name ($pkg, ${secs}s)"
			# "|| rc=1", not set -e: this also runs inside an "if" in e2e, where set -e does nothing
			go test -run '^$' -fuzz "^$name\$" -fuzztime "${secs}s" -fuzzminimizetime 5s "$pkg" || { rc=1; echo "fuzz: $name failed" >&2; }
		done
	done
	return $rc
}

race() {
	step "go test -race ${RACE_PART:-}"
	gotest -race "${RACE_PART:-}"
}

e2e() {
	if ! python3 -c 'import playwright' 2>/dev/null; then
		echo "e2e needs Python Playwright: pip install playwright && playwright install chromium (or the engine in OUTPOST_E2E_BROWSER)" >&2
		exit 1
	fi
	export OUTPOST_E2E_DIR="$ROOT/testing/e2e/run"
	trap 'sh "$ROOT/testing/e2e/run.sh" down >/dev/null 2>&1 || true' EXIT
	step "start the rig"
	sh testing/e2e/run.sh up
	python3 testing/e2e/rigreset.py save
	# groups.py goes first: it expects no groups yet and drags rows in a short sidebar.
	scripts="groups.py steer.py edit.py rerun.py taskmenu.py projmenu.py projfiles.py projdrop.py mobile.py dropzone.py projectnew.py taskbranches.py bigfiles.py gitwalk.py finishpr.py chatpage.py chatsidebar.py sendkey.py composer.py staleui.py keepsel.py idletab.py placement.py users.py userscope.py chatthink.py chatmd.py schedules.py schedchat.py settingssearch.py tokenscope.py tokenusage.py researchpane.py chatpane.py threadfile.py projthreads.py askcards.py catchup.py pause.py reposkills.py labsuite.py connectors.py importapps.py connoauth.py mcpprogram.py updinterval.py pickbestall.py taskrewind.py attack.py inject.py"
	# E2E_FULL (the nightly run) also runs every other browser script, about 25 more minutes; until 2026-12-11 these
	# only ran by hand, so they had gone stale unseen
	# (TestE2EScriptsAreRun fails for a script in no list). shots.py is a screenshot helper, not a test, and stays out.
	if [ "${E2E_FULL:-}" = 1 ]; then
		scripts="$scripts everyday.py a11y.py advisor.py assume.py brand.py wizard.py newuser.py browserpass.py browserpass_new.py cad.py chat3d.py chatcluster.py chatcmds.py chatimages.py chatpaste.py chatpicker.py chatpolish.py chatqueue.py chatreact.py chatskills.py chattask.py chatversions.py docs.py embeddings.py energy.py gpucheck.py memory.py modelsampling.py modelupload.py nodetools.py panelresize.py panextras.py preview.py projectreads.py toolscript.py projectshare.py projsettings.py projpane.py projresearch.py projdraft.py prreview.py research.py ownnet.py runcode.py scalepages.py settingsphone.py speech.py stash.py stashdrop.py storagechats.py taskmode.py plannerpick.py tryout.py tightfit.py usability1.py usability2.py usability3.py usability4.py claudekey.py usability5.py userprefs.py waitmark.py webfixes.py webfixes2.py webfixes3.py nodebulk.py laptop.py nodesscale.py nodesettings.py manyperf.py yearsdata.py safariphone.py robotfinds.py languages.py notifyact.py messaging.py discord.py sealedapps.py callcapture.py launch.py routedecide.py secondcopy.py manyusers.py worklimits.py badmodels.py"
		scripts="$scripts opinion.py notices.py"
		scripts="$scripts addnode.py bgskills.py chatload.py fileview.py httpapis.py modelcleanup.py modellibrary.py modelshare.py phonefit.py phonesweep.py pjwelcome.py recall.py refusedsave.py errorwords.py setdefaults.py skills.py sshservers.py statuspost.py triggers.py updchannel.py labbench.py"
		scripts="$scripts clientlibs.py manytabs.py slowdevice.py"
		scripts="$scripts read_shared.py read_settings.py read_project.py read_tasks.py read_artifacts.py read_chat.py read_nodes.py read_totals.py inputmethod.py fable_web.py"
		scripts="$scripts again_page.py again_chat.py again_art.py again_project.py again_tasks.py again_nodes.py again_models.py again_settings.py again_rest.py trustcert.py subtaskrows.py typedtext.py"
		scripts="$scripts flow.py soak.py chaos.py askrestart.py crash.py drill.py damage.py move.py robot.py gone.py"
		scripts="$scripts leaks.py"
	fi
	# update_rollback.py goes last: it uploads a higher version, which later scripts would show as an available update.
	scripts="$scripts backup_restore.py update_rollback.py"
	# A failing script does not stop the run: the scripts after it still run, and the failures are listed at the end
	# (one red script used to hide the 24 behind it). OUTPOST_E2E_ONLY="a.py b.py" runs just those (pull requests).
	if [ -n "${OUTPOST_E2E_ONLY:-}" ]; then scripts="$OUTPOST_E2E_ONLY"; fi
	# A run for a second browser (OUTPOST_E2E_BROWSER, the nightly Firefox job) is there for what the browser changes.
	# Scripts that open no browser (soak.py, backup_restore.py and the like) give the same result as
	# in the Chromium run of the same branch, so they are left out here.
	other_browser=""
	case "${OUTPOST_E2E_BROWSER:-chromium}" in chromium) ;; *) other_browser=1 ;; esac
	if [ -n "$other_browser" ] && [ -z "${OUTPOST_E2E_ONLY:-}" ]; then
		kept=""
		for s in $scripts; do
			if grep -qE 'pwlaunch|playwright' "testing/e2e/$s"; then kept="$kept $s"; else echo "no browser in $s: left to the Chromium run"; fi
		done
		scripts="$kept"
	fi
	# E2E_PART=1/2 runs the first script and every second one after it, 2/2 the ones between, in the same order. The
	# nightly Chromium run is shared by two machines this way (.github/workflows/e2e.yml).
	case "${E2E_PART:-}" in
	"") ;;
	[1-9]/[1-9])
		scripts=$(printf '%s\n' $scripts | awk -v part="${E2E_PART%/*}" -v parts="${E2E_PART#*/}" 'NR % parts == part % parts')
		if [ "${E2E_PART%/*}" -gt "${E2E_PART#*/}" ] || [ -z "$scripts" ]; then echo "E2E_PART=$E2E_PART: there is no such part" >&2; exit 2; fi
		echo "part $E2E_PART:" $scripts ;;
	*) echo "E2E_PART must look like 1/2, got: $E2E_PART" >&2; exit 2 ;;
	esac
	failed=""
	limit=""
	if command -v timeout >/dev/null 2>&1; then limit="timeout -k 30 2700"; fi # a script that hangs must not hold the run (soak.py is the longest)
	for s in $scripts; do
		step "e2e: $s"
		if ! $limit python3 "testing/e2e/$s"; then
			failed="$failed $s"
			echo "FAILED: $s" >&2
			# keep the controller and node logs next to each failure for the artifact upload
			mkdir -p "$OUTPOST_E2E_DIR/failed"
			cp "$OUTPOST_E2E_DIR/ctl.log" "$OUTPOST_E2E_DIR/failed/${s%.py}-ctl.log" 2>/dev/null || true
			cp "$OUTPOST_E2E_DIR/node.log" "$OUTPOST_E2E_DIR/failed/${s%.py}-node.log" 2>/dev/null || true
		fi
		# settings a script changed and did not put back, passed or failed, would decide how the scripts after it end
		python3 testing/e2e/rigreset.py restore || true
	done
	if [ -n "$failed" ]; then
		echo "e2e: these scripts failed:$failed" >&2
		exit 1
	fi
}

case "${1:-fast}" in
fast) fast ;;
test) step "go test"; gotest ;;
race) race ;;
e2e) e2e ;;
perf) perf ;;
late) late ;;
fuzz) fuzz ;;
all) fast; race; e2e ;;
*) echo "usage: sh testing/run_all.sh [fast|test|race|e2e|perf|late|fuzz|all]" >&2; exit 2 ;;
esac
step "done: ${1:-fast} passed"
