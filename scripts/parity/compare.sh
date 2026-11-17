#!/usr/bin/env bash
# Runs the original Bun API (port 8788) and the Go API (port 8789) side by side without provider
# keys, sends both the same requests, and saves the answers for diff.py.
#
#   make build
#   scripts/parity/compare.sh /path/to/avatar-sign
#   python3 scripts/parity/diff.py scripts/parity/out
set -u
SRC=$(cd "$1" && pwd)
HERE=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$HERE/out" && cd "$HERE/out" && rm -f body.* hdr.* && cp ../sample.vtt .
start() {
  env CEREBRAS_API_KEY= EXA_API_KEY= ADMIN_SECRET=parity DATABASE_URL=:memory: \
      DICTIONARY_PATH=$SRC/packages/sign-assets/dictionary.json PORT=$1 "${@:2}" > server.$1.log 2>&1 &
}
start 8788 bun $SRC/apps/api/src/index.ts
start 8789 "$HERE/../../bin/signstream-api"
trap 'kill $(jobs -p) 2>/dev/null' EXIT
for i in $(seq 1 100); do curl -sf localhost:8788/api/health >/dev/null && curl -sf localhost:8789/api/health >/dev/null && break; sleep 0.2; done
V=abcdefghijk
req() { local name=$1 path=$2; shift 2; for port in 8788 8789; do curl -s -m 10 -D hdr.$port.$name -o body.$port.$name -H 'X-Forwarded-For: 9.9.9.9' "$@" "http://localhost:$port$path"; done; }
req health /api/health
req health_flags /api/health
req signs /api/signs
req signs_isl "/api/signs?lang=ISL"
req upload "/api/captions/$V" -X POST -H 'x-admin-secret: parity' -H 'content-type: text/vtt' --data-binary @sample.vtt
req vtt_processing "/api/sign-track/$V/vtt"
for i in $(seq 1 50); do
  s1=$(curl -s "localhost:8788/api/sign-track?videoId=$V" | python3 -c 'import json,sys;print(json.load(sys.stdin)["status"])')
  s2=$(curl -s "localhost:8789/api/sign-track?videoId=$V" | python3 -c 'import json,sys;print(json.load(sys.stdin)["status"])')
  [ "$s1" = ready ] && [ "$s2" = ready ] && break; sleep 0.2
done
req track "/api/sign-track?videoId=$V"
req vtt "/api/sign-track/$V/vtt"
req upload_form "/api/captions/$V?title=Lava" -X POST -H 'x-admin-secret: parity' -F file=@sample.vtt
sleep 1
req track_form "/api/sign-track?videoId=$V"
req upload_noadmin "/api/captions/$V" -X POST --data-binary @sample.vtt
req upload_notvtt "/api/captions/$V" -X POST -H 'x-admin-secret: parity' --data-binary 'hello'
req upload_empty "/api/captions/$V" -X POST -H 'x-admin-secret: parity' --data-binary $'WEBVTT\n'
req upload_badid "/api/captions/short" -X POST -H 'x-admin-secret: parity' --data-binary @sample.vtt
req badid "/api/sign-track?videoId=bad"
req noid "/api/sign-track"
req badlang "/api/sign-track?videoId=$V&lang=BSL"
req norefresh "/api/sign-track?videoId=$V&refresh=1"
req discover "/api/discover?q=volcanoes"
req discover_short "/api/discover?q=a"
req signref "/api/sign-reference?word=lava"
req signref_bad "/api/sign-reference?word=%3Cx%3E"
req vtt_missing "/api/sign-track/zzzzzzzzzzz/vtt"
req vtt_badid "/api/sign-track/short/vtt"
req notfound /api/nope
req cors /api/health -H 'Origin: https://www.youtube.com'
req cors_ext /api/health -H "Origin: chrome-extension://abcdefghijklmnopabcdefghijklmnop"
req cors_bad /api/health -H 'Origin: https://evil.example'
