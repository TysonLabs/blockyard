#!/bin/sh
set -eu

unset CDPATH
SCRIPT="$(cd -- "$(dirname "$0")" && pwd)/blockyard-host"
TEST_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/blockyard-host-test.XXXXXX")"
trap 'rm -rf "$TEST_ROOT"' EXIT

STUBS="$TEST_ROOT/stubs"
mkdir "$STUBS"

make_binary() {
	path="$1"
	version="$2"
	printf '%s\n' '#!/bin/sh' "[ \"\${1:-}\" = version ] || exit 2" "echo $version" >"$path"
	chmod 755 "$path"
}

cat >"$STUBS/uname" <<'EOF'
#!/bin/sh
case "${1:-}" in
-s) echo Darwin ;;
-m) echo arm64 ;;
*) exit 2 ;;
esac
EOF

cat >"$STUBS/id" <<'EOF'
#!/bin/sh
[ "${1:-}" = -u ] || exit 2
echo 501
EOF

cat >"$STUBS/shasum" <<'EOF'
#!/bin/sh
for arg do file="$arg"; done
printf 'testsum  %s\n' "$file"
EOF

cat >"$STUBS/curl" <<'EOF'
#!/bin/sh
out=""
url=""
take_out=0
for arg do
	if [ "$take_out" -eq 1 ]; then
		out="$arg"
		take_out=0
		continue
	fi
	if [ "$arg" = -o ]; then
		take_out=1
		continue
	fi
	url="$arg"
done
case "$url" in
*/SHA256SUMS)
	printf '%s\n' 'testsum  blockyard-darwin-arm64' >"$out"
	;;
*/blockyard-darwin-arm64)
	cp "$FAKE_NEW_BINARY" "$out"
	;;
*/healthz)
	printf '%s\n' "$url" >>"$FAKE_HEALTH_LOG"
	[ "${FAKE_HEALTHY:-0}" -eq 1 ]
	;;
*)
	exit 2
	;;
esac
EOF

cat >"$STUBS/launchctl" <<'EOF'
#!/bin/sh
command="$1"
printf '%s' "$command" >>"$FAKE_LAUNCH_LOG"
shift
printf ' %s' "$@" >>"$FAKE_LAUNCH_LOG"
printf '\n' >>"$FAKE_LAUNCH_LOG"
if [ "${FAKE_FAIL_KICKSTART:-0}" -eq 1 ] && [ "$command" = kickstart ]; then
	exit 1
fi
exit 0
EOF

chmod 755 "$STUBS"/*
export PATH="$STUBS:/usr/bin:/bin"
export FAKE_HEALTH_LOG="$TEST_ROOT/health.log"
export FAKE_LAUNCH_LOG="$TEST_ROOT/launch.log"

NEW_BINARY="$TEST_ROOT/new-blockyard"
make_binary "$NEW_BINARY" new
export FAKE_NEW_BINARY="$NEW_BINARY"

# A non-loopback listen address is a supported BLOCKYARD_ADDR. The service
# check must call that address, and launchd must create its data and log files
# with owner-only permissions.
INSTALL_HOME="$TEST_ROOT/install home"
mkdir "$INSTALL_HOME"
: >"$FAKE_HEALTH_LOG"
: >"$FAKE_LAUNCH_LOG"
HOME="$INSTALL_HOME" BLOCKYARD_ADDR="192.0.2.10:9090" FAKE_HEALTHY=1 \
	sh "$SCRIPT" install >/dev/null
PLIST="$INSTALL_HOME/Library/LaunchAgents/io.github.tysonlabs.blockyard.plist"
grep -A1 '<key>Umask</key>' "$PLIST" | grep -q '<integer>63</integer>' || {
	echo "FAIL: launchd service does not use an owner-only umask" >&2
	exit 1
}
grep -qx 'http://192.0.2.10:9090/healthz' "$FAKE_HEALTH_LOG" || {
	echo "FAIL: health check did not use the configured listen address" >&2
	exit 1
}

# If launchd cannot start the replacement, update must restore the old binary
# even though `set -e` is active, and it must not claim that old is running.
UPDATE_HOME="$TEST_ROOT/update home"
UPDATE_BASE="$UPDATE_HOME/Library/Application Support/Blockyard"
UPDATE_PLIST="$UPDATE_HOME/Library/LaunchAgents/io.github.tysonlabs.blockyard.plist"
mkdir -p "$UPDATE_BASE/bin" "$(dirname "$UPDATE_PLIST")"
make_binary "$UPDATE_BASE/bin/blockyard" old
printf '%s\n' plist >"$UPDATE_PLIST"
: >"$FAKE_HEALTH_LOG"
: >"$FAKE_LAUNCH_LOG"
set +e
output="$(HOME="$UPDATE_HOME" FAKE_FAIL_KICKSTART=1 sh "$SCRIPT" update 2>&1)"
status=$?
set -e
[ "$status" -ne 0 ] || {
	echo "FAIL: update succeeded after launchd rejected the restart" >&2
	exit 1
}
[ "$("$UPDATE_BASE/bin/blockyard" version)" = old ] || {
	echo "FAIL: update did not restore the old binary" >&2
	exit 1
}
[ ! -e "$UPDATE_BASE/bin/blockyard.previous" ] || {
	echo "FAIL: rollback left the backup in place" >&2
	exit 1
}
case "$output" in
*'the old binary was restored, but no healthy service could be confirmed'*) ;;
*)
	echo "FAIL: rollback message did not describe the unconfirmed service state" >&2
	exit 1
	;;
esac
[ "$(grep -c '^kickstart ' "$FAKE_LAUNCH_LOG")" -eq 2 ] || {
	echo "FAIL: update did not try to restart both new and restored binaries" >&2
	exit 1
}

echo "blockyard-host tests passed"
