#!/bin/bash
# Tests the Go sender against the Kotlin receiver, and USB mode against a fake
# adb. Everything runs on this Mac; no phone is used.
set -euo pipefail
cd "$(dirname "$0")/.."
REPO=$PWD
export JAVA_HOME=${JAVA_HOME:-/opt/homebrew/opt/openjdk@17}
export ANDROID_HOME=${ANDROID_HOME:-/opt/homebrew/share/android-commandlinetools}
T=$(mktemp -d)
RPID= CABLE=
cleanup() { kill $RPID $CABLE 2>/dev/null; rm -rf "$T"; }
trap cleanup EXIT
export ANDROID_ADB_SERVER_PORT=5138 # nothing is there until the cable test, and it is never the real one
export DROIDDROP_ADB="$REPO/scripts/testdata/bin/adb" DROIDDROP_HOME="$T/home"
fail() { echo "FAIL: $1"; [ -f "$T/out" ] && tail -5 "$T/out"; exit 1; }
pass() { echo "ok: $1"; }

(cd engine && go build -o "$T/droiddrop" ./cmd/droiddrop)
D="$T/droiddrop"
CP=$(cd android && ./gradlew -q --console=plain :core:testClasspath | sed -n 's/^CP=//p')

# Many small files, awkward names, an empty file and folder, and big files.
SRC="$T/src files"
mkdir -p "$SRC/many" "$SRC/empty folder" "$SRC/ünï/深い/$(printf 'long%.0s' {1..40})"
python3 - "$SRC" <<'P'
import os, sys
s = sys.argv[1]
for i in range(3000):
    d = f"{s}/many/{i % 30}"; os.makedirs(d, exist_ok=True)
    open(f"{d}/{i}.txt", "wb").write(os.urandom(i % 5000))
open(f"{s}/words.txt", "w").write("".join(f"line {i} of some text\n" for i in range(2000000)))
P
echo quote > "$SRC/it's \$HOME & more.txt"
echo deep > "$SRC/ünï/深い/$(printf 'long%.0s' {1..40})/$(printf 'name%.0s' {1..40}).txt"
: > "$SRC/zero"
head -c 200000003 /dev/urandom > "$SRC/big.bin"
head -c 150000000 /dev/urandom > "$SRC/big2.bin"
NAME=$(basename "$SRC")

start() {
  exec 7>&- 2>/dev/null || true; rm -f "$T/owner"; mkfifo "$T/owner"
  "$JAVA_HOME/bin/java" -cp "$CP" dev.droiddrop.core.TestReceiverKt "$T/phone" "$T/state" "${1:-47484}" 47475 "$T/shared" < "$T/owner" > "$T/recv" 7>&- &
  RPID=$!
  exec 7> "$T/owner" # what the phone's owner does goes in here
  for _ in $(seq 100); do grep -q CODE= "$T/recv" && break; sleep 0.1; done
  PORT=$(sed -n 's/^PORT=//p' "$T/recv"); CODE=$(sed -n 's/^CODE=//p' "$T/recv")
}
mkdir -p "$T/phone" "$T/shared/Movies/Old" "$T/shared/.hidden"
start

"$D" pair --host 127.0.0.1:$PORT --code AAAA-AAAA > "$T/out" 2>&1 && fail "wrong code accepted"
grep -q "Wrong code" "$T/out" || fail "wrong code message"
pass "wrong code refused"
"$D" pair --host 127.0.0.1:$PORT --code "$CODE" --name Test > "$T/out" 2>&1 || fail "pair"
"$D" pair --host 127.0.0.1:$PORT --code "$CODE" > "$T/out" 2>&1 && fail "code reused"
pass "paired, and the code works only once"
[ "$(stat -f %Lp "$T/home/devices.json")" = 600 ] || fail "token file is readable by others"
ID=$(python3 -c "import json;print(json.load(open('$T/home/devices.json'))[0]['id'])")
"$D" devices --json | python3 -c "
import json,sys; d=json.load(sys.stdin)
assert d['usb'][0]['model']=='Fake Phone', d
print('ok: devices listed; found over the network:', d['wifi'][0]['online'])" || fail devices

# Interrupt a transfer, restart the receiver, then finish.
"$D" send --wifi "$ID" --json "$SRC" > "$T/out" 2>&1 & S=$!
for _ in $(seq 400); do [ -n "$(find "$T/phone/.droiddrop-partial" -name 'p*.log' -size +0 2>/dev/null | head -1)" ] && break; sleep 0.01; done
kill -9 $S 2>/dev/null || true; wait $S 2>/dev/null || true
kill $RPID; wait $RPID 2>/dev/null || true
start
"$D" send --wifi "$ID" --json "$SRC" > "$T/out" 2>&1 || fail "send after interruption"
tail -1 "$T/out" | python3 -c "
import json,sys; e=json.loads(sys.stdin.read()); assert e['ok'] and e['filesFailed']==0
assert e['bytesDone']+e['bytesSkipped']==e['bytesFound'], e
assert e['filesDone']+e['filesSkipped']==e['filesFound'], e
print('ok: resumed; %d bytes skipped, %d sent' % (e['bytesSkipped'], e['bytesDone']))" || fail "totals"
diff -r "$SRC" "$T/phone/$NAME" || fail "wifi copy differs"
pass "Wi-Fi copy is identical"

# Drop the receiver mid-transfer and bring it back at another address, as when
# the Mac moves to the phone's hotspot. The sender should find it on its own.
rm -rf "$T/phone/$NAME"
"$D" send --wifi "$ID" --json "$SRC" > "$T/out" 2>&1 & S=$!
for _ in $(seq 400); do [ -d "$T/phone/$NAME/many" ] && break; sleep 0.01; done
kill -9 $RPID; wait $RPID 2>/dev/null || true
start 47485
[ "$PORT" = 47485 ] || fail "port did not change"
wait $S || fail "did not survive a dropped connection"
diff -r "$SRC" "$T/phone/$NAME" || fail "copy differs after reconnecting"
pass "survived a dropped connection and a new address"

# With the phone plugged in as well, both ways are used; then the cable is pulled.
(cd engine && go build -o "$T/fakephone" ./cmd/fakephone)
for how in stays pulled; do
  rm -rf "$T/phone/$NAME"
  "$T/fakephone" -listen 127.0.0.1:5138 -sdcard "$T/none" > "$T/cable" & CABLE=$!
  for _ in $(seq 50); do grep -q ready "$T/cable" && break; sleep 0.1; done
  "$D" send --wifi "$ID" --verify --json "$SRC" > "$T/out" 2>&1 & S=$!
  if [ $how = pulled ]; then for _ in $(seq 400); do grep -q '"over":"both"' "$T/out" && break; sleep 0.01; done; kill -9 $CABLE; fi
  wait $S || fail "Wi-Fi and cable, $how"
  kill $CABLE 2>/dev/null || true; wait $CABLE 2>/dev/null || true; CABLE=
  grep -q '"over":"both"' "$T/out" || fail "the cable was not used"
  tail -1 "$T/out" | python3 -c "
import json,sys; e=json.loads(sys.stdin.read()); assert e['ok'] and e['filesFailed']==0 and e['filesRepaired']==0, e
assert e['bytesDone']+e['bytesSkipped']==e['bytesFound'] and e['filesDone']+e['filesSkipped']==e['filesFound'], e" || fail "totals with the cable"
  diff -r "$SRC" "$T/phone/$NAME" || fail "copy over Wi-Fi and cable differs"
done
pass "Wi-Fi and the cable are used together, and it carries on when the cable is pulled"

"$D" send --wifi "$ID" --json "$SRC" > "$T/out" 2>&1 || fail "second send"
tail -1 "$T/out" | grep -q '"filesDone":1,' || fail "files were sent twice" # the empty folder
pass "second send skips everything"

# Damage files on the "phone" without changing their size or date.
damage() {
  for f in "$1/$NAME/big.bin" "$1/$NAME/many/7/2437.txt"; do
    touch -r "$f" "$T/stamp"
    printf 'XXXXXXXX' | dd of="$f" bs=1 seek=1000 conv=notrunc 2>/dev/null
    touch -r "$T/stamp" "$f"
  done
}
repaired() { # checks the final report
  tail -1 "$T/out" | python3 -c "
import json,sys; e=json.loads(sys.stdin.read())
assert e['ok'] and e['filesRepaired']==$1 and e['filesChecked']>0, e
assert e['bytesDone']+e['bytesSkipped']==e['bytesFound'] and e['filesDone']+e['filesSkipped']==e['filesFound'], e"
}
damage "$T/phone"
"$D" send --wifi "$ID" --json "$SRC" > "$T/out" 2>&1 || fail "send over damaged files"
cmp -s "$SRC/big.bin" "$T/phone/$NAME/big.bin" && fail "damage was not hidden, so the next test proves nothing"
"$D" send --wifi "$ID" --verify --json "$SRC" > "$T/out" 2>&1 || fail "wifi verify"
repaired 2 || fail "wifi verify report"
diff -r "$SRC" "$T/phone/$NAME" || fail "wifi verify did not repair"
pass "Wi-Fi verify finds and repairs corrupt files"

[ "$("$D" folders --wifi "$ID" --json)" = '["Movies"]' ] && [ "$("$D" folders --wifi "$ID" --json Movies)" = '["Old"]' ] || fail "wifi folders"
"$D" folders --wifi "$ID" ../ > "$T/out" 2>&1 && fail "listed outside shared storage"
"$D" send --wifi "$ID" --dest ../escape "$SRC/zero" > "$T/out" 2>&1 && fail "sent outside shared storage"
[ ! -e "$T/escape" ] || fail "escaped shared storage"
"$D" send --wifi "$ID" --verify --dest "Movies/New one" --json "$SRC" > "$T/out" 2>&1 || fail "wifi chosen folder"
repaired 0 || fail "wifi chosen folder report"
diff -r "$SRC" "$T/shared/Movies/New one/$NAME" || fail "copy in the chosen folder differs"
[ -z "$(find "$T/shared" -name '.droiddrop*')" ] || fail "temporary files left in the chosen folder"
pass "Wi-Fi sends to a chosen folder"

"$D" send --wifi "$ID" --dest "Movies/New one/$NAME" --json "$SRC" > "$T/out" 2>&1 || fail "wifi same-name folder"
tail -1 "$T/out" | grep -q '"filesDone":1,' || fail "wifi same-name folder was sent again"
diff -r "$SRC" "$T/shared/Movies/New one/$NAME" || fail "wifi nested a folder of the same name"
pass "Wi-Fi fills a folder of the same name"

# --- From the phone to the Mac
M="$T/mac home"; mkdir -p "$M/Downloads/Work" "$M/Library"; echo secret > "$M/Library/key"; echo report > "$M/Downloads/Work/report.txt"
ln -s "$M/Library" "$M/Downloads/Work/sneaky"
until_line() { for _ in $(seq 300); do grep -q "$1" "$2" && return; sleep 0.1; done; tail -3 "$2"; fail "waiting for: $1"; }
"$D" ls --wifi "$ID" --json Movies | python3 -c "import json,sys; d=json.load(sys.stdin); assert [(e['name'],e['dir']) for e in d]==[('New one',True),('Old',True)], d" || fail "wifi ls"
"$D" get --wifi "$ID" --to "$T/got" --json "Movies/New one/$NAME" > "$T/out" 2>&1 || fail "wifi get"
rmdir "$SRC/empty folder" # only files are fetched
diff -r "$SRC" "$T/got/$NAME" || fail "fetched copy differs"
"$D" get --wifi "$ID" --to "$T/got" --json "Movies/New one/$NAME" > "$T/out" 2>&1 || fail "second get"
tail -1 "$T/out" | grep -q '"filesDone":0,"filesSkipped":3006' || fail "fetched twice"
echo different > "$T/got/$NAME/zero"
"$D" get --wifi "$ID" --to "$T/got" "Movies/New one/$NAME/zero" "Movies/New one/$NAME" > "$T/out" 2>&1 || fail "third get"
[ "$(cat "$T/got/$NAME/zero")" = different ] && [ -f "$T/got/$NAME/zero (2)" ] || fail "a file on the Mac was replaced"
[ -z "$(find "$T/got" -name '.droiddrop*')" ] || fail "temporary files left on the Mac"
pass "Wi-Fi fetches files from the phone and never replaces one on the Mac"

HOME="$M" "$D" link --wifi "$ID" --browse --to "$T/inbox" > "$T/link" 2>&1 & LPID=$!
until_line '"state":"connected"' "$T/link"
echo "send $SRC" >&7; until_line '^SENT' "$T/recv"
grep -q "filesDone=3006, filesFailed=0" "$T/recv" || { grep SENT "$T/recv"; fail "owner's count"; }
diff -r "$SRC" "$T/inbox/$NAME" || fail "copy sent by the phone differs"
grep '"type":"done"' "$T/link" | tail -1 | grep -q '"job":"incoming".*"ok":true' || fail "incoming report"
pass "The phone sends files to the Mac"
echo "list " >&7; until_line '^LIST Downloads/$' "$T/recv"
echo "list Downloads/Work" >&7; until_line '^LIST report.txt$' "$T/recv" # not the link that leads out
for bad in Library .ssh Downloads/../Library Downloads/Work/sneaky /etc; do : > "$T/recv.n"; n=$(grep -c ^ERROR "$T/recv" || true)
  echo "list $bad" >&7; for _ in $(seq 50); do [ "$(grep -c ^ERROR "$T/recv" || true)" -gt "$n" ] && break; sleep 0.1; done
  [ "$(grep -c ^ERROR "$T/recv")" -gt "$n" ] || fail "the phone could look in $bad"; done
echo "fetch Downloads/Work/report.txt" >&7; for _ in $(seq 100); do [ -f "$T/phone/report.txt" ] && break; sleep 0.1; done
[ "$(cat "$T/phone/report.txt")" = report ] || fail "fetching from the Mac"
pass "The phone browses only the shared folders on the Mac and fetches from them"
kill -9 $RPID; wait $RPID 2>/dev/null || true; until_line '"state":"off"' "$T/link"
start 47484; for _ in $(seq 100); do [ "$(grep -c '"state":"connected"' "$T/link")" = 2 ] && break; sleep 0.1; done
[ "$(grep -c '"state":"connected"' "$T/link")" = 2 ] || fail "the link did not come back"
kill $LPID; wait $LPID 2>/dev/null || true
HOME="$M" "$D" link --wifi "$ID" --to "$T/inbox" > "$T/link" 2>&1 & LPID=$!; until_line '"state":"connected"' "$T/link"
echo "list Downloads" >&7; until_line '^ERROR Browsing is off' "$T/recv"; kill $LPID; wait $LPID 2>/dev/null || true
pass "The link reports a phone that is off, reconnects, and keeps browsing off by default"

rm "$T/state/identity.key"; kill $RPID; wait $RPID 2>/dev/null || true; start # where the Mac last saw the real one
"$D" send --wifi "$ID" "$SRC/zero" > "$T/out" 2>&1 && fail "sent to an impostor"
grep -q "not the phone you paired" "$T/out" || fail "impostor message"
pass "refuses a phone with another certificate"

U="$T/usb it's"
"$D" send --usb FAKE123 --dest "$U" --json "$SRC" > "$T/out" 2>&1 || fail "usb send"
diff -r "$SRC" "$U/$NAME" || fail "usb copy differs"
pass "USB copy is identical"
"$D" send --usb FAKE123 --dest "$U" --json "$SRC" > "$T/out" 2>&1 || fail "second usb send"
tail -1 "$T/out" | grep -q '"filesDone":0,' || fail "usb files were sent twice"
pass "second USB send skips everything"
damage "$U"
mkdir "$U/private"; chmod 000 "$U/private" # unrelated folders must not get in the way
"$D" send --usb FAKE123 --dest "$U" --verify --json "$SRC" > "$T/out" 2>&1 || fail "usb verify"
repaired 2 || fail "usb verify report"
diff -r "$SRC" "$U/$NAME" || fail "usb verify did not repair"
chmod 755 "$U/private"
pass "USB verify finds and repairs corrupt files"
rm "$U/$NAME/many/3/"*.txt
"$D" send --usb FAKE123 --dest "$U/$NAME" --json "$SRC" > "$T/out" 2>&1 || fail "usb same-name folder"
tail -1 "$T/out" | grep -q '"filesDone":100,' || fail "usb same-name folder count"
diff -r "$SRC" "$U/$NAME" || fail "usb nested a folder of the same name"
pass "USB fills a folder of the same name"
"$D" ls --usb FAKE123 --json "$U/$NAME" | python3 -c "import json,sys; d={e['name']:e for e in json.load(sys.stdin)}; assert d['many']['dir'] and d['big.bin']['size']==200000003, d" || fail "usb ls"
"$D" get --usb FAKE123 --to "$T/gotusb" --json "$U/$NAME" > "$T/out" 2>&1 || fail "usb get"
diff -r "$SRC" "$T/gotusb/$NAME" || fail "copy fetched over USB differs"
"$D" get --usb FAKE123 --to "$T/gotusb" --json "$U/$NAME" > "$T/out" 2>&1; tail -1 "$T/out" | grep -q '"filesDone":0,"filesSkipped":3006' || fail "fetched twice over USB"
"$D" get --usb FAKE123 --to "$T/gotusb" "$U/missing" > "$T/out" 2>&1 && fail "a missing file was not reported"
pass "USB fetches files from the phone"
mkdir "$U/.hidden"
"$D" folders --usb FAKE123 --json "$U" | python3 -c "import json,sys; assert json.load(sys.stdin)==['private','src files']" || fail "usb folders"
pass "USB lists folders"
rm -rf "$U"; touch "$T/failonce"
FAKE_ADB_FAIL_ONCE="$T/failonce" "$D" send --usb FAKE123 --dest "$U" --json "$SRC" > "$T/out" 2>&1 || fail "usb retry"
[ ! -e "$T/failonce" ] || fail "the failure was not triggered"
diff -r "$SRC" "$U/$NAME" || fail "usb copy differs after a retry"
pass "USB retries after a dropped stream"

mkfile -n 20g "$U/huge.bin"
"$D" get --usb FAKE123 --to "$T/stopped" --json "$U/huge.bin" > "$T/out" 2>&1 & S=$!
sleep 0.5; kill $S; for _ in $(seq 100); do kill -0 $S 2>/dev/null || break; sleep 0.1; done
kill -0 $S 2>/dev/null && fail "fetching over USB did not stop"
grep -q '"message":"stopped' "$T/out" && [ -z "$(find "$T/stopped" -type f)" ] || fail "a stopped fetch left files behind"
rm "$U/huge.bin"
pass "fetching over USB stops when asked"

# Unplug the phone for longer than all the retries take, then plug it in again.
rm -rf "$U"; mkdir -p "$U"
FAKE_ADB_UNPLUGGED="$T/unplugged" "$D" send --usb FAKE123 --dest "$U" --verify --json "$SRC" > "$T/out" 2>&1 & S=$!
for _ in $(seq 400); do [ -d "$U/$NAME" ] && break; sleep 0.01; done
touch "$T/unplugged"; sleep 9; kill -0 $S || fail "gave up while the phone was unplugged"
rm "$T/unplugged"; wait $S || fail "did not carry on after plugging in"
grep -q '"note":"The phone is disconnected' "$T/out" || fail "no message while unplugged"
tail -1 "$T/out" | grep -q '"note"' && fail "message stayed after plugging in"
diff -r "$SRC" "$U/$NAME" || fail "copy differs after unplugging"
pass "USB waits for an unplugged phone and carries on"

# Names Android refuses, and a file the phone cannot save.
mkdir "$T/odd"; echo 1 > "$T/odd/a\"b?c:d|e*.txt"; echo 2 > "$T/odd/fine"; echo 3 > "$T/odd/blocked"
"$D" send --usb FAKE123 --dest "$U" "$T/odd" > "$T/out" 2>&1 || fail "odd names"
[ "$(ls "$U/odd")" = "$(printf 'a＂b？c：d｜e＊.txt\nblocked\nfine')" ] || fail "odd names on the phone"
rm "$U/odd/blocked" "$U/odd/fine"; mkdir -p "$U/odd/blocked/x"
"$D" send --usb FAKE123 --dest "$U" --json "$T/odd" > "$T/out" 2>&1 && fail "a file that was not saved was not reported"
[ "$(grep -c '"type":"file_error"' "$T/out")" = 1 ] && [ -f "$U/odd/fine" ] || fail "one bad file spoiled the rest"
pass "USB adapts odd names, and one bad file does not stop the rest"

mkdir "$T/bad"; echo ok > "$T/bad/good"; echo no > "$T/bad/locked"; chmod 000 "$T/bad/locked"; ln -s good "$T/bad/link"
"$D" send --usb FAKE123 --dest "$U" --json "$T/bad" > "$T/out" 2>&1 && fail "unreadable file not reported"
[ "$(grep -c '"type":"file_error"' "$T/out")" = 2 ] && [ -f "$U/bad/good" ] || fail "file errors"
pass "unreadable files are reported and the rest are sent"
echo "All passed."
