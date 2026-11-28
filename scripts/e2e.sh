#!/usr/bin/env bash
# End-to-end test of the real qshare binary against a relay.
#
#   scripts/e2e.sh <path-to-qshare-binary> <relay-address> [big-file-MB]
#
# Each case runs `send` and `receive` as separate processes, then checks the
# sha256 of the result and which path (direct/relay) both sides reported.
set -uo pipefail

BIN=$(realpath "$1"); RELAY=$2; BIG_MB=${3:-200}
WORK=$(mktemp -d); trap 'rm -rf "$WORK"' EXIT
PASS=0; FAIL=0
export QSHARE_RELAY=$RELAY

ok()   { echo "  PASS  $*"; PASS=$((PASS+1)); }
bad()  { echo "  FAIL  $*"; FAIL=$((FAIL+1)); }

# run_pair <name> <src> <expected-path> [extra send flags] -- [extra recv flags]
run_pair() {
  local name=$1 src=$2 want=$3; shift 3
  local sflags=() rflags=() side=s
  for a in "$@"; do
    if [[ $a == -- ]]; then side=r; continue; fi
    if [[ $side == s ]]; then sflags+=("$a"); else rflags+=("$a"); fi
  done
  local d="$WORK/case-$name"; mkdir -p "$d/out"
  # stdout is the bare code when not a TTY
  "$BIN" send "$src" "${sflags[@]}" >"$d/code" 2>"$d/send.log" &
  local spid=$!
  for _ in $(seq 1 200); do [[ -s $d/code ]] && break; sleep 0.1; done
  local code; code=$(head -1 "$d/code")
  if [[ -z $code ]]; then bad "$name: no code"; cat "$d/send.log"; kill $spid 2>/dev/null; return; fi
  local start=$SECONDS
  (cd "$d/out" && "$BIN" receive "$code" --yes "${rflags[@]}" 2>"$d/recv.log")
  local rc=$?; wait $spid; local sc=$?
  local secs=$((SECONDS-start))
  if [[ $rc -ne 0 || $sc -ne 0 ]]; then
    bad "$name: exit send=$sc recv=$rc"; tail -3 "$d/send.log" "$d/recv.log"; return
  fi
  local got="$d/out/$(basename "$src")"
  local h1 h2
  if [[ -d $src ]]; then
    h1=$(cd "$src" && find . -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum)
    h2=$(cd "$got" && find . -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum)
  else
    h1=$(sha256sum <"$src"); h2=$(sha256sum <"$got")
  fi
  local path; path=$(grep -oE 'via (direct|relay)' "$d/recv.log" | awk '{print $2}')
  if [[ $h1 != "$h2" ]]; then bad "$name: sha256 mismatch"; return; fi
  if [[ $path != "$want" ]]; then bad "$name: path=$path want=$want"; return; fi
  ok "$name ($(du -sh "$src" | cut -f1), $path, ${secs}s)"
}

expect_fail() {
  local name=$1 src=$2 pattern=$3; shift 3
  local d="$WORK/case-$name"; mkdir -p "$d/out"
  "$BIN" send "$src" --relay-only >"$d/code" 2>"$d/send.log" &
  local spid=$!
  for _ in $(seq 1 200); do [[ -s $d/code ]] && break; sleep 0.1; done
  local code; code=$(head -1 "$d/code")
  local bad_code; bad_code=$("$@" <<<"$code")
  (cd "$d/out" && timeout 60 "$BIN" receive "$bad_code" --yes --relay-only 2>"$d/recv.log")
  local rc=$?; wait $spid; local sc=$?
  if [[ $rc -ne 0 && $sc -ne 0 ]] && grep -qi "$pattern" "$d/recv.log" && [[ -z $(ls "$d/out") ]]; then
    ok "$name (both sides refused, nothing written)"
  else
    bad "$name: send=$sc recv=$rc"; tail -2 "$d/send.log" "$d/recv.log"
  fi
}

echo "Preparing test files in $WORK ..."
head -c 0 /dev/zero >"$WORK/empty.bin"
head -c 1 /dev/urandom >"$WORK/one.bin"
head -c 65536 /dev/urandom >"$WORK/chunk.bin"
head -c 65537 /dev/urandom >"$WORK/chunk1.bin"
head -c $((5*1024*1024)) /dev/urandom >"$WORK/five.bin"
head -c $((BIG_MB*1024*1024)) /dev/urandom >"$WORK/big.bin"
mkdir -p "$WORK/folder/sub/deeper" "$WORK/folder/emptydir"
echo hello >"$WORK/folder/a.txt"
head -c 300000 /dev/urandom >"$WORK/folder/sub/deeper/b.bin"
cp "$WORK/five.bin" "$WORK/folder/sub/name with spaces.bin"

echo "Relay: $RELAY"
run_pair empty    "$WORK/empty.bin"  relay --relay-only
run_pair one-byte "$WORK/one.bin"    relay --relay-only
run_pair 64KiB    "$WORK/chunk.bin"  relay --relay-only
run_pair 64KiB+1  "$WORK/chunk1.bin" relay --relay-only
run_pair 5MiB-relay  "$WORK/five.bin" relay --relay-only
run_pair 5MiB-direct "$WORK/five.bin" direct
run_pair fallback "$WORK/five.bin"   relay --debug-no-direct --direct-timeout 3s -- --debug-no-direct
run_pair big-direct "$WORK/big.bin"  direct
run_pair big-relay  "$WORK/big.bin"  relay --relay-only
run_pair folder   "$WORK/folder"     direct
expect_fail wrong-code "$WORK/one.bin" "wrong code" sed -E 's/-[a-z]+$/-wrongword/'

echo "Parallel transfers:"
for i in 1 2 3; do run_pair "parallel-$i" "$WORK/five.bin" relay --relay-only >"$WORK/par$i.out" & done; wait
for i in 1 2 3; do
  cat "$WORK/par$i.out"
  if grep -q PASS "$WORK/par$i.out"; then PASS=$((PASS+1)); else FAIL=$((FAIL+1)); fi
done

echo
echo "Result: $PASS passed, $FAIL failed"
[[ $FAIL -eq 0 ]]
