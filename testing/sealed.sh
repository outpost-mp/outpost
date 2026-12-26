#!/bin/sh
# The attack tests of the sealed space (internal/sandbox, sealed_linux_test.go) and the read-only tests of the
# private file tree (root_linux_test.go) as a systemd service with its
# own cgroup, the way a node runs. In a plain "go test" they skip what the machine does not allow; here a
# missing part is a failure. Needs root through sudo, systemd, cgroup v2 and Linux on amd64 or arm64.
#
# On Ubuntu it lets ordinary programs make user namespaces again until the next start, so run it on a
# throwaway machine. CI runs it as part of "run_all.sh fast".
set -eu
cd "$(dirname "$0")/.."
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
chmod 755 "$dir"
CGO_ENABLED=0 go test -c -o "$dir/sandbox.test" ./internal/sandbox
if [ -e /proc/sys/kernel/apparmor_restrict_unprivileged_userns ]; then
	sudo sysctl -q -w kernel.apparmor_restrict_unprivileged_userns=0
fi
sudo systemd-run -q --wait --pipe --collect --unit "outpost-sealed-test-$$" -p "User=$(id -un)" \
	-p "Delegate=memory pids cpu" -p DelegateSubgroup=node -p OOMPolicy=continue -p WorkingDirectory=/ \
	-E OUTPOST_TEST_SEALED=1 -E "PATH=$PATH" "$dir/sandbox.test" -test.v -test.run 'Sealed|SandboxReadOnly|SandboxWritableFolder|SandboxNoSetuid'
