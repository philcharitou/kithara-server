#!/bin/sh
# Makes testdata/upgrade/<version>: runs that released version for real, customizes a
# library through its API the way a user would, and keeps its data, its book folders,
# and what it answered (expected/). upgrade_test.go then starts this version on them.
# From the repository root, after a release:
#
#   docker run --rm -v "$PWD:/src" -w /src golang:1.26-alpine sh testdata/upgrade/make.sh v0.9.1
set -eu
V="$1"
apk add -q ffmpeg curl jq git >/dev/null
git config --global --add safe.directory /src
mkdir -p "/tmp/src-$V" && git -C /src archive "$V" | tar -x -C "/tmp/src-$V"
(cd "/tmp/src-$V" && CGO_ENABLED=0 go build -o "/tmp/ks-$V" .)
K="/tmp/ks-$V"
O="/src/testdata/upgrade/$V"; rm -rf "$O"; mkdir -p "$O/data" "$O/books" "$O/expected"
D="$O/data"; B="$O/books"
ffmpeg -y -v quiet -f lavfi -i anullsrc=r=22050:cl=mono -t 1 -c:a aac -b:a 16k -map_metadata -1 /tmp/s.m4b
ffmpeg -y -v quiet -f lavfi -i color=c=red:s=16x16 -frames:v 1 /tmp/red.jpg
ffmpeg -y -v quiet -f lavfi -i color=c=blue:s=16x16 -frames:v 1 /tmp/blue.jpg
cp_a() { mkdir -p "$(dirname "$B/$1")"; cp /tmp/s.m4b "$B/$1"; }
cp_a "Audiobooks/Elena Marchetti/The Cartographer's Daughter/The Cartographer's Daughter.m4b"
cp_a "Audiobooks/Jonah Kessler/Salt and Starlight/part 1.m4b"
cp_a "Audiobooks/Jonah Kessler/Salt and Starlight/part 2.m4b"
cp /tmp/blue.jpg "$B/Audiobooks/Jonah Kessler/Salt and Starlight/cover.jpg"
cp_a "Audiobooks/Winter Counting/CD 1/track 01.m4b"
cp_a "Audiobooks/Winter Counting/CD 2/track 01.m4b"
cp_a "Audiobooks/Mara Quill/Two Halves/Part One/01.m4b"
cp_a "Audiobooks/Mara Quill/Two Halves Part Two/01.m4b"
cp_a "Audiobooks/Loose Book.m4b"
cp_a "Kids/Gruffalo/gruffalo.m4b"

L="--data $D --library Audiobooks=$B/Audiobooks --library Kids=$B/Kids"
$K user add phil --admin --password 'correct horse' $L >/dev/null 2>&1
$K user add kid --password 'battery staple' --libraries kids $L >/dev/null 2>&1 || $K user add kid --password 'battery staple' $L
$K serve $L --addr 127.0.0.1:18090 --rescan 0 --name "Old Shelf" >/tmp/log 2>&1 &
PID=$!
for i in $(seq 50); do curl -fs 127.0.0.1:18090/api/health >/dev/null && break; sleep 0.2; done
U=http://127.0.0.1:18090
tok() { curl -fs -X POST $U/api/auth -H 'content-type: application/json' -d "{\"username\":\"$1\",\"password\":\"$2\",\"device\":\"$3\"}" | jq -r .token; }
P=$(tok phil 'correct horse' phone); P2=$(tok phil 'correct horse' laptop); KT=$(tok kid 'battery staple' tablet)
req() { # METHOD PATH TOKEN [BODY]
  if [ $# -ge 4 ]; then curl -s -o /tmp/r -w '%{http_code}' -X "$1" "$U$2" -H "authorization: Bearer $3" -H 'content-type: application/json' -d "$4"
  else curl -s -o /tmp/r -w '%{http_code}' -X "$1" "$U$2" -H "authorization: Bearer $3"; fi; }
ok() { c=$(req "$@"); case $c in 2*) ;; *) echo "WARN $V $1 $2 -> $c $(head -c 200 /tmp/r)" >&2;; esac; }
id() { curl -fs $U/api/library -H "authorization: Bearer $P" | jq -r --arg t "$1" '.books[] | select(.title==$t) | .id' | head -1; }
CART=$(id "The Cartographer's Daughter"); SALT=$(id "Salt and Starlight"); WINT=$(id "Winter Counting")
LOOSE=$(id "Loose Book"); ONE=$(id "Two Halves"); TWO=$(id "Two Halves Part Two")
GRUF=$(curl -fs $U/api/library -H "authorization: Bearer $KT" | jq -r '.books[0].id')
echo "ids: $CART $SALT $WINT $LOOSE $ONE $TWO $GRUF" >&2

# Customized metadata, covers, chapters.
ok PUT /api/books/$SALT/metadata $P '{"title":"Salt & Starlight","subtitle":"A Voyage","authors":["Jonah Kessler","Ana Ruiz"],"narrators":["Sam Hale"],"series":"Tides","seriesIndex":2,"description":"Edited by hand.","publishedYear":"2019","genres":["Fantasy"]}'
ok PUT /api/books/$LOOSE/metadata $P '{"title":"Not So Loose","authors":["Pat Doe"]}'
c=$(curl -s -o /tmp/r -w '%{http_code}' -X PUT $U/api/books/$CART/cover -H "authorization: Bearer $P" -H 'content-type: image/jpeg' --data-binary @/tmp/red.jpg); echo "cover $c" >&2
ok PUT /api/books/$WINT/chapters $P '{"chapters":[{"title":"Opening","startMs":0},{"title":"The Thaw","startMs":1000}]}'
# Merge the parts of one book into a single file (0.8.0 on).
if [ "$V" != v0.7.3 ]; then
  ok POST /api/books/$SALT/files/merge $P '{}'
  for i in $(seq 100); do st=$(curl -fs $U/api/files/jobs -H "authorization: Bearer $P"); echo "$st" | grep -q '"running"\|"queued"' || break; sleep 0.3; done
  echo "jobs: $(echo "$st" | head -c 300)" >&2
  ok POST /api/rescan $P
  sleep 2
fi

# Progress, on two devices and the child's.
NOW=$(($(date +%s)*1000))
ok PUT /api/progress/$SALT $P "{\"positionMs\":1500,\"updatedAt\":$((NOW-60000)),\"speed\":1.25}"
ok PUT /api/progress/$CART $P2 "{\"positionMs\":900,\"updatedAt\":$((NOW-50000)),\"finished\":true}"
ok PUT /api/progress/$WINT $P "{\"positionMs\":1200,\"updatedAt\":$((NOW-40000))}"
ok PUT /api/progress/$GRUF $KT "{\"positionMs\":400,\"updatedAt\":$((NOW-30000))}"
# Bookmarks.
ok POST /api/bookmarks/$SALT $P '{"positionMs":700,"label":"The storm"}'
ok POST /api/bookmarks/$WINT $P2 '{"positionMs":1100,"label":"Snow"}'
# Lists.
ok POST /api/collections $P "{\"name\":\"Sea Stories\",\"description\":\"Salt and more\",\"bookIds\":[\"$SALT\",\"$CART\"]}"
ok POST /api/collections $P "{\"name\":\"For Kids\",\"bookIds\":[\"$GRUF\"]}"
ok POST /api/playlists $P "{\"name\":\"Next up\",\"bookIds\":[\"$WINT\",\"$SALT\"]}"
ok POST /api/playlists $KT "{\"name\":\"Bedtime\",\"bookIds\":[\"$GRUF\"]}"
# Sessions, one on a phone folder book (0.8.1 on).
ok POST /api/sessions $P "{\"sessions\":[{\"id\":\"s1\",\"bookId\":\"$SALT\",\"startedAt\":$((NOW-600000)),\"endedAt\":$((NOW-540000)),\"startPositionMs\":0,\"endPositionMs\":1500,\"listenedMs\":60000}]}"
[ "$V" = v0.7.3 ] || ok POST /api/sessions $P "{\"sessions\":[{\"id\":\"s2\",\"bookId\":\"ext_0123456789abcdef01234567\",\"title\":\"Phone Book\",\"author\":\"Someone\",\"startedAt\":$((NOW-400000)),\"endedAt\":$((NOW-300000)),\"startPositionMs\":0,\"endPositionMs\":9000,\"listenedMs\":100000}]}"
# Server settings, a hook, backups, a transcript.
ok PUT /api/settings $P '{"name":"Phil Shelf","rescanMinutes":30}'
ok POST /api/hooks $P '{"name":"Phone","url":"https://ntfy.invalid/kithara","format":"ntfy","events":["book.added"]}'
ok PUT /api/backups/settings $P '{"daily":true,"hour":3,"keep":4}'
ok PUT /api/books/$SALT/transcript/chapters/0 $P '{"status":"DONE","model":"tiny.en","engine":"whisper","passages":[{"startMs":0,"endMs":800,"text":"Salty night."}]}'
# A device signed out, so a revoked token stays revoked.
GONE=$(tok phil 'correct horse' oldphone); ok DELETE /api/devices/$(curl -fs $U/api/devices -H "authorization: Bearer $P" | jq -r '.devices[] | select(.name=="oldphone") | .id') $P

# What the old server says, as the apps saw it.
E="$O/expected"
get() { curl -fs "$U$1" -H "authorization: Bearer $2" | jq -S . > "$E/$3.json" || echo "WARN get $1" >&2; }
for who in phil:$P kid:$KT; do n=${who%%:*}; t=${who#*:}
  for p in library progress bookmarks collections playlists sessions me stats; do get /api/$p $t $n-$p; done
done
for p in users settings hooks libraries backups; do get /api/$p $P admin-$p; done
get /api/books/$SALT/transcript $P salt-transcript
jq -n --arg p "$P" --arg p2 "$P2" --arg k "$KT" --arg gone "$GONE" '{phil:$p, laptop:$p2, kid:$k, revoked:$gone}' > "$E/tokens.json"
for b in $(jq -r '.books[].id' "$E/phil-library.json"); do
  h=$(curl -fs $U/covers/$b -H "authorization: Bearer $P" | sha256sum | cut -c1-64) || h=none
  echo "$b $h"
done | jq -Rn '[inputs | split(" ") | {(.[0]): .[1]}] | add' > "$E/covers.json"
kill $PID; wait $PID 2>/dev/null || true
grep -i 'error\|panic' /tmp/log >&2 || true
rm -rf "$D/backups"; find "$E" -size 0 -delete # routes that version did not have
echo "done $V: $(du -sh "$O" | cut -f1)" >&2
