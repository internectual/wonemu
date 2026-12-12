#!/bin/sh
# End-to-end WON client probe against the standalone wonemu binary.
# usage: won_interop_test.sh <won_interop_probe> <wonemu_bin>
set -eu
PROBE="$1"
WONEMU_BIN="$2"
DIR=$(mktemp -d)
trap 'rm -rf "$DIR"' EXIT

PORT=$((22000 + RANDOM % 9000))
"$WONEMU_BIN" --log-dir "$DIR" --base-port "$PORT" --client-binary /nonexistent \
    --backends '[{"kind":"native","auth":true,"master":false,"irc":false}]' >"$DIR/out.log" 2>&1 &
EMU_PID=$!
trap 'kill "$EMU_PID" 2>/dev/null || true; wait "$EMU_PID" 2>/dev/null || true; rm -rf "$DIR"' EXIT

i=0
while ! grep -q "Ready on" "$DIR/out.log" 2>/dev/null; do
    i=$((i + 1))
    [ "$i" -gt 100 ] && { echo "wonemu did not start"; cat "$DIR/out.log"; exit 1; }
    kill -0 "$EMU_PID" 2>/dev/null || { echo "wonemu exited"; cat "$DIR/out.log"; exit 1; }
    sleep 0.1
done

OUT=$("$PROBE" 127.0.0.1 "$PORT" "$DIR/verifier.der" Tribes2Server Tribes2Server Tribes2Server) || { echo "$OUT"; exit 1; }
echo "$OUT"
case "$OUT" in OK*) exit 0 ;; *) exit 1 ;; esac
