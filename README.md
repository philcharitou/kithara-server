# kithara-server

A small, self-hosted server for the [Kithara](https://kithara-app.com) audiobook apps.
Point it at a folder of audiobooks and it becomes a library you can stream or download
from any of your devices, with your listening position and bookmarks following you
between them.

One static binary, no database, no accounts beyond the ones you create. State is a
handful of JSON files. It implements version 1 of the
[Kithara sync protocol](https://kithara-app.com/sync-protocol).

## Requirements

- Linux, macOS or Windows; any architecture Go builds for (releases ship linux/amd64,
  linux/arm64 for a Raspberry Pi or a NAS, macOS and Windows).
- **ffmpeg** on the PATH. `ffprobe` reads durations, tags and chapters; `ffmpeg` pulls
  embedded cover art out of files that have it. (`apt install ffmpeg`, `brew install ffmpeg`,
  or the Windows build from ffmpeg.org.)

## Quick start

```bash
kithara-server user add phil                  # asks for a password (8+ characters); the first user is the admin
kithara-server serve --library ~/Audiobooks --data ~/.kithara-server --name "Phil's shelf"
```

Then in Kithara: **Add a library > Kithara sync server**, address `http://your-machine:8080`,
your user name and password. The app checks `/api/health`, signs in, and syncs.

`kithara-server scan --library ~/Audiobooks` prints what the server sees without serving.

**The web page.** Open the server's address in a browser (`http://your-machine:8080`)
and sign in with the same account. Everyone can browse their libraries, see their
listening stats, download a book as a zip, and sign out their devices. Admins can also
rescan, find and edit metadata (with covers), and manage users and their library access.
It's part of the binary and uses the same API as the apps. For everyone:

- **Listen in the browser**: a player bar with chapters, ±30 s, speed, a sleep timer,
  bookmarks and media keys. Your place is saved like the apps save it, so you can carry on
  from your phone.
- The library as a table, as covers, or **by series and by author**; mark books finished or
  start them over; see, play from and delete bookmarks; download a book as a zip.
- Listening stats, your devices, and an **Account** page to change your own password.

For admins, also:

- **Libraries**: add folders from a picker, and **upload** audiobooks into them (drag in
  folders or files).
- **Maintenance**: files the last scan skipped and why, and books missing a cover, author,
  narrator or description, with **bulk matching** against Audible, Open Library or Google
  Books (review the matches, apply the ticked ones in one go).
- Per book: find or edit details, **change the cover** (upload a picture), **edit chapters**.
- **Activity**: who listened to what, and recent sessions. **Users**, and **Settings**: the
  server's name, how often it rescans (no restart needed), and a **backup** download of
  everything that can't be rebuilt from the audiobook folders.

Dark by default, in the apps' colours; the sun in the top bar switches to light.

**Adding libraries without restarting.** An admin can add a folder as a library from the
web page (the folder button in the Library tab's top bar, which opens a picker over the
server's own disk) or from the command line:

```bash
kithara-server library add Lectures /srv/talks
kithara-server library list
kithara-server library remove Lectures
```

These are kept in `libraries.json` in the data folder and picked up on the next scan.
Libraries given with `--library` stay as they are and can only be changed there. With
neither, the server starts with no libraries (or `./library` if there is one), ready for
an admin to add some. Removing a library takes its books off every device but leaves
the files, and everyone's places in them, alone: add the folder back and both return.

**More than one library.** Give `--library` once per folder, optionally named:

```bash
kithara-server serve --library ~/Audiobooks --library Kids=/srv/kids --library Lectures=/srv/talks
```

The apps still see one catalogue (that is what the protocol has); each book carries a
`library` field naming its folder, `GET /api/libraries` lists them with counts, and
`GET /api/library?library=Kids` returns just one. In the environment, separate folders
with `:` (`;` on Windows). A folder that cannot be read at scan time (an unmounted share)
keeps the books from its last good scan instead of vanishing from every device.

## How the library folder is read

- A **folder with audio files directly in it** is a book; the files are its parts, in
  natural order (`part 1`, `part 2`, `part 10`).
- A folder with **only `CD 1`, `CD 2`, `Disc 3`, `Part 4` subfolders** is one book, the
  discs joined in order.
- An **audio file sitting beside book folders**, or at the top level, is a book of its own.
- Any nesting above that is just organisation (`Author/Series/Book/` works).
- Formats: m4b, m4a, mp4, aac, mp3, ogg, opus, flac, wav, wma, mka.
- **Metadata** is gathered from several places, each overriding the one before:
  1. **Folder names.** `Author/Book` and `Author/Series/Book` give author and series; a
     book folder named `3 - Title`, `Book 3 - Title`, `(1999) Title` or
     `Title {Narrator}` gives the series number, year and narrator.
  2. **File tags.** Title from `album` (or `title` for a single file), author from
     `artist`/`album_artist`, narrator from `composer`, series from `series`/`grouping`,
     series number from `series-part`, description from `description`/`comment`, plus
     `genre`, `date`, `publisher`, `language`, `isbn`, `asin` and `subtitle`.
  3. **`desc.txt`** (description) and **`reader.txt`** (narrator) in the book folder.
  4. **An `.opf` file** (`metadata.opf`, or the only `.opf` in the folder), as Calibre
     and audiobookshelf write them.
  5. **`metadata.json`**, audiobookshelf's own format, including its chapter list. A
     library audiobookshelf has already tidied comes across as it was.
- **Chapters** are read from the files (m4b chapter atoms, mp3 chapter frames) and laid
  onto one combined timeline across parts. Files without embedded chapters get one
  chapter each, named from their `title` tag or file name.
- **Cover**: `cover.jpg`/`cover.png`/`folder.jpg` in the folder, else the artwork embedded in
  the first file.
- Titles are tidied: Audible's "Title: Series, Book 3" and "Series 3: Title" give the
  series and number (the latter only when the series' name is in the title), look-alike
  colons from file names become ":", and "(Unabridged)" goes. A "Read by …" comment
  gives the narrator, and placeholder comments ("Chapter 80") are not descriptions.
- Metadata and covers an admin has matched or edited (see below) override all of the
  above.
- Each book folder gets a tiny `.kithara-id` file so its id survives renames and moves
  and your listening position stays attached. If the folder is read-only, the id is kept
  in the data folder keyed by path instead (and a rename then looks like a new book).

Changed and new books are picked up every `--rescan` interval (default 10 minutes), on a
`POST /api/rescan` from an admin, and at start. Probing is cached by file size
and modification time, so rescans of a large unchanged library cost almost nothing.

## Users, roles and devices

The first user you add is an **admin**; later ones are plain **users** unless you say
otherwise. Admins can rescan, manage users and devices, and match or edit metadata.
Users listen. A user can also be limited to some libraries, and books outside them don't
exist as far as that user's devices are concerned. Admins always see everything.

```bash
kithara-server user add anna                        # a plain user who sees every library
kithara-server user add sam --libraries Kids        # sees only the Kids library
kithara-server user role anna admin                 # or back to: user
kithara-server user libraries sam Kids,Lectures     # or: all
kithara-server user list                            # names, roles, libraries, device counts
kithara-server user devices anna                    # where anna is signed in, and when last seen
kithara-server user signout anna 3f9a1c0b2d4e       # one device, by the id from `user devices`
kithara-server user signout anna                    # every device
```

These commands work on the data folder while the server is running (for example via
`docker exec`). The server picks the changes up on the next request, with no restart.
Users from a version before roles existed all become admins on upgrade, because back
then everyone could do everything. Demote any who shouldn't be. The last admin can't
be demoted or removed.

### Single sign-on

People can also sign in through an identity provider that speaks OpenID Connect
(Authelia, Authentik, Keycloak, Google and others). Register Kithara with the provider
as a web app (confidential, or public with PKCE), with the redirect address
`https://your.server/api/oidc/callback`, then fill in **Settings → Single sign-on** on
the web page: the issuer, the client id and secret, and the address browsers reach this
server at.

An existing account is linked by its owner: on the **Account** page, **Link single
sign-on** sends them to the provider once, and from then on that sign-in reaches this
account, even if their name changes there. Someone the provider knows but this server
doesn't is turned away, unless you tick "make an account", which gives them a new plain
account named after the provider's `preferred_username` claim (or another claim you
choose). You can also have listener accounts linked by name on their first sign-in, but
never admin accounts, and only do it if nobody can choose their own user name at the
provider.

## Transcripts

The server can transcribe books with [whisper.cpp](https://github.com/ggml-org/whisper.cpp),
usually far faster than a phone can, and keeps the transcripts for the web page's
read-along and search and for the apps. The Docker image includes whisper.cpp. Elsewhere,
build or install it so that `whisper-cli` is on the PATH, or set `KITHARA_WHISPER` to
its path. The server finds it within a minute, without a restart.

In **Settings → Transcription**, pick a model and download it. The English-only tiny,
base, small and medium models are the ones for English books; large-v3-turbo handles
other languages. Then transcribe books one at a time from their pages, or the whole
library at once. Tick **Transcribe new books automatically** to have every book that
arrives later (uploaded, copied in, or in a newly added library) queued as soon as a scan
finds it, in all libraries or only the ones you pick. Chapters are queued and worked through one at a time, and the queue
survives restarts. ffmpeg cuts each chapter out of the book's files (even when it runs
across two), and whisper.cpp's voice-activity detector starts each passage where the
speech starts.

Apps can also send up transcripts they made on the phone. Transcripts are kept per
book, are shared by everyone who can see it, and survive edits to its chapters, but
not changes to its audio files.

## Chapter names from transcripts

Rips without chapter marks of their own leave titles like "001" or "Chapter 12", which
are wrong as soon as a book opens with credits or a prologue. The narrator usually reads
the heading aloud, so once a book has a transcript, **Name chapters** on its page
suggests names from what is said at the start of each chapter ("Chapter 14: Entering
Hungry Eyes Vendor Village", "Prologue", "Opening credits"), to review and save. A
chapter number that breaks the order is taken for a mishearing and left out, and a gap
is only filled in when the count is exactly right. The same works for many books at
once from the library (tick them, **Name chapters**), changing only titles that are
just a number. The Android app names chapters the same way.

## Changing the files

From a book's page (**Change the files**) or for many ticked books at once, an admin can:

- **write the details into the files**: title, author, narrator, series, description,
  chapters and cover as the server shows them (matched and edited ones included) go into
  the audio files themselves, so they are right in any other player too. m4b, m4a, mp3,
  FLAC and Ogg; other formats are left alone.
- **merge several files into one m4b**, with chapters (the files become the chapters if
  there were none), details and cover. AAC parts are joined as they are; anything else is
  encoded to AAC at about its own bitrate. The old files move into `.originals` in the
  book's folder (scans skip it), or are deleted if you tick that.

Each new file is written beside the old one and checked (its length must match) before it
takes the old one's place, so a failure changes nothing. The book keeps its id, so
everyone's place, bookmarks and its transcript carry over. Jobs run one at a time;
Maintenance shows them. The server must be able to write to the book's folder: in
Docker, files copied in as root are not writable by the server's user
(`chown -R 1000:1000` the library, or copy them in as that user).

## Backups

**Settings → Backups** downloads a backup at any time, makes one on the server now, and
can make one every day at a set hour, keeping the newest few, in `backups/` in the data
folder or a folder of your choosing (not inside a library). A backup is a zip of
everything that can't be rebuilt from the audiobook folders: accounts and password
hashes, everyone's progress, bookmarks, playlists and listening, transcripts,
collections, added libraries, saved details and covers, and the settings. To restore,
unzip it into the data folder of a stopped server.

## Notifications

**Settings → Notifications** adds webhooks: the server POSTs to an address when things
happen, for whichever events you tick. Formats:

- **JSON**, for scripts, Home Assistant, n8n and the like:
  `{"event": "book.added", "at": 1793300000000, "server": "Home", "message": "New: Dune", "data": {"bookIds": ["…"], "titles": ["Dune"]}}`
- **ntfy**: the message as the body, with a title, to an `https://ntfy.sh/<topic>` (or
  your own ntfy) address.
- **Discord**: to a channel's webhook address.

Events: `book.added`, `transcription.finished` (a whole book), `transcription.failed`,
`backup.finished`, `backup.failed`, `files.finished`, `files.failed` (merging or writing
details) and `scan.problems` (a scan could not use some files). Each is tried three times;
**Send a test** checks a hook straight away.

## Metadata matching

An admin can look a book up with **Audible**, **Open Library** or **Google Books** and
keep the result:

```bash
kithara-server match 8f949203900f                     # list Audible's results (ids: `scan`)
kithara-server match --provider openlibrary 8f949203900f
kithara-server match --title "The Hobbit" --region uk 8f949203900f
kithara-server match --apply 1 8f949203900f           # keep the first result and its cover
kithara-server match --clear 8f949203900f             # forget it again
```

The server contacts these services only when an admin asks, for one book at a time. The
chosen metadata is saved in the data folder, never written into the library, so a
read-only library works. It overrides everything read from the library. Covers are only
fetched over https from the providers' image hosts. Google Books often answers
`429 Too Many Requests` without an API key; set `KITHARA_GOOGLE_BOOKS_KEY` to use one.

## Data folder

```
users.json            user names, roles, libraries and password hashes (PBKDF2-SHA256, 600k rounds)
tokens.json           device tokens, one per sign-in, with when each was last seen
users/<name>/progress.json
users/<name>/bookmarks.json
users/<name>/sessions.json  listening sessions, sent by the apps or worked out from progress
users/<name>/playlists.json
collections.json      collections, shared by everyone
oidc.json             the identity provider set-up, client secret included
transcripts/<bookId>.json  transcripts, made here or sent up by the apps
transcription.json    the transcription model, threads and language
transcribe-queue.json chapters waiting to be transcribed
models/               whisper.cpp models, downloaded on first use
backups/              daily and on-demand backups (unless another folder is chosen)
backups.json          the backup schedule
hooks.json            notification webhooks
probe-cache.json      ffprobe results, by file
covers/               artwork extracted from files, and covers chosen by matching
metadata/<bookId>.json  metadata an admin matched or edited (audiobookshelf's format)
ids-<library>.json    ids by path, for each library (ids.json in older versions)
libraries.json        libraries added from the web page or `kithara-server library add`
settings.json         server name and rescan interval set from the web page
```

Settings → Backups does this for you, on demand or every day; by hand, keep
`users.json`, the `users/` folder, `collections.json`, `oidc.json`, `hooks.json`,
`transcripts/` and `metadata/` (plus `covers/*-match.*`).
Everything else is rebuilt from the library.
Removing a user (`user remove NAME`) signs their devices out and moves their
listening state aside rather than deleting it.

## Running it properly

**As a service (systemd):**

```ini
[Unit]
Description=Kithara audiobook server
After=network.target

[Service]
User=kithara
ExecStart=/usr/local/bin/kithara-server serve
Environment=KITHARA_LIBRARY=/srv/audiobooks
Environment=KITHARA_DATA=/var/lib/kithara-server
Environment=KITHARA_ADDR=127.0.0.1:8080
Environment=KITHARA_NAME=Home
Restart=on-failure

[Install]
WantedBy=multi-user.target
```

**Docker:**

```bash
docker run -d --name kithara \
  -v /srv/audiobooks:/library:ro -v kithara-data:/data -p 8080:8080 \
  ghcr.io/philcharitou/kithara-server
docker exec -it kithara kithara-server user add phil
```

(`:ro` on the library means ids are kept in the data volume instead of sidecar files;
drop it if you want the sidecars.)

To keep several libraries, or to add them later from the web page, mount a folder that
holds them, and name the first:

```bash
docker run -d --name kithara   -v /srv/books:/books -v kithara-data:/data -p 8080:8080   -e KITHARA_LIBRARY=Audiobooks=/books/Audiobooks   ghcr.io/philcharitou/kithara-server
```

Then **Libraries → Add** can make or pick `/books/Kids` beside it. The container only
sees what is mounted into it, and a library can't be inside another one.

**On a server in the cloud.** `deploy/` has a Docker Compose setup with Caddy for HTTPS,
and a script that sets it all up on a fresh Ubuntu or Debian server (any small VPS:
Hetzner, Oracle's free ARM servers, Netcup and so on), or on a computer at home (below):

```bash
curl -fsSLO https://raw.githubusercontent.com/philcharitou/kithara-server/main/deploy/deploy.sh
sudo bash deploy.sh --domain books.example.com --name "Our books"
```

It installs Docker, writes `/opt/kithara` (`docker-compose.yml`, `Caddyfile`, `.env`, and
`books/` for the library folders), opens ports 80 and 443 (in ufw if it is on, and in the
iptables rules Oracle Cloud's Ubuntu images ship with), starts everything
and asks for the first account. Without `--domain` it uses `<ip>.sslip.io`, which needs
no DNS. Run it again any time; it keeps what is there.

**On a computer at home.** An old laptop or a mini PC in a cupboard works as well, and
costs nothing to rent. With `--home` nothing is opened to the internet: the script
installs [Tailscale](https://tailscale.com) (free for personal use), signs the machine in
to your Tailscale network, and serves the server there over HTTPS at an address like
`https://basement.your-tailnet.ts.net`:

```bash
sudo bash deploy.sh --home --name "Our books"
```

Install Tailscale on each phone that listens and sign in with the same account (or invite
the family to your tailnet); the apps then reach the server from anywhere, on Wi-Fi or
mobile data. If Tailscale asks, turn on HTTPS for your tailnet at the link it prints. On a
laptop the script also stops closing the lid from suspending it (from the next restart);
keep it plugged in. The
choice is kept in `.env` (`COMPOSE_PROFILES` empty for home, `public` for Caddy), so later
runs and updates work the same; to move it onto the internet, run the script again with
`--domain`.

To move a server you already run: download a backup from Settings → Backups, copy it to
the new server, and run the script with `--restore kithara-backup-….zip` (accounts,
everyone's progress, transcripts, collections and settings come along; devices sign in
again). Then copy the library folders into `/opt/kithara/books/` with their hidden
`.kithara-id` files (`rsync -a` or `scp -r` keep them), `chown -R 1000:1000` them, and
press Rescan: the books keep their ids, so everything lines up. Point the apps at the new
address. Processor threads for transcription come along too: check them in Settings
against the new machine.

**Transcribing on the graphics card.** The `-vulkan` image (`ghcr.io/philcharitou/kithara-server:latest-vulkan`,
amd64) has whisper.cpp built for Vulkan, which is usually several times faster than
the processor. Give the container the GPU:

```bash
# AMD or Intel: the render device, and its group (the number from `getent group render`)
docker run … --device /dev/dri --group-add 105 ghcr.io/philcharitou/kithara-server:latest-vulkan
# NVIDIA, with the NVIDIA Container Toolkit installed
docker run … --gpus all -e NVIDIA_DRIVER_CAPABILITIES=compute,utility,graphics ghcr.io/philcharitou/kithara-server:latest-vulkan
```

With no GPU it transcribes on the processor, as the normal image does. The server's log
shows the device whisper.cpp picked (`whisper-cli: ggml_vulkan: …`) when the first chapter
starts. Docker Desktop on Windows and macOS passes only NVIDIA cards through to
containers; there, run the server natively with a Vulkan build of whisper-cli instead
(set `KITHARA_WHISPER` to it).

**HTTPS.** Plain `http://` is fine on your own Wi-Fi. Anywhere else, put it behind a
reverse proxy that terminates TLS (Caddy does this with two lines; nginx with certbot
works too) and bind the server to `127.0.0.1`. The token in every request is a bearer
credential, so treat the connection like a password.

```
# Caddyfile
audiobooks.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

The proxy must pass `Range` requests through untouched (they all do by default) and
should not buffer responses for large files (`proxy_buffering off;` in nginx keeps
seeking snappy).

## Building

```bash
go build .                               # this machine
GOOS=linux GOARCH=arm64 go build .       # a Raspberry Pi or ARM NAS
go test ./...                            # needs ffmpeg on the PATH
```

Standard library only; no dependencies to fetch.

## Protocol notes for other clients

Everything the app talks is in the protocol document. Server specifics:

- `PUT /api/progress/{bookId}` takes an optional `sentAt` (the device's clock when it
  sends), and moves `updatedAt` onto the server's clock by the difference, so devices
  whose clocks disagree compare fairly. It clamps `positionMs` to the book's duration and answers
  `409` with the stored record when the incoming `updatedAt` is older.
- `POST /api/sessions` takes an optional `sentAt` too, and moves the sessions' times the
  same way.
- `GET /api/library` carries an `ETag`; send it back as `If-None-Match` to get `304`
  when nothing has changed.
- `POST /api/rescan` (admin) triggers a scan and returns the book count.
- `DELETE /api/progress/{bookId}` forgets a position (not used by the app; handy for
  scripts).
- Progress records also carry `startedAt` and `finishedAt`, kept by the server.
- `GET /api/health` lists optional `features`: `collections`, `playlists`,
  `reportedSessions`, `folderSessions`, `oidc`, `transcripts`, and `transcription` when whisper.cpp is
  installed.
- **Transcripts:** `GET /api/books/{id}/transcript` returns `chapters` (`index`,
  `status` DONE or PARTIAL, `model`, `engine`) and `passages` (`chapterIndex`,
  `startMs`, `endMs`, `text`), on the book's timeline. `PUT
  /api/books/{id}/transcript/chapters/{index}` with `status`, `model`, `engine` and
  `passages` stores one chapter from an app, up to about 40 characters of text per second
  of the chapter. A chapter that is already DONE is only replaced by an admin (`409`
  otherwise). `GET /api/transcripts/search?q=` (optionally
  `&bookId=`) searches them. `POST /api/books/{id}/transcribe` (`chapters`, `again`)
  queues chapters for the server (`again`, redoing finished ones, is for admins; a
  listener may have 2,000 chapters waiting), and `DELETE` on the same path stops them
  (a listener's own; an admin's, all of the book's).
  `GET /api/transcription` shows the engine and the queue. Admins also have
  `PUT /api/settings/transcription`, `POST`/`DELETE /api/transcription/models/{id}`,
  `POST /api/transcription/library` and `DELETE /api/transcription/queue`.
- `GET /api/sessions` (optionally `?bookId=` and `?since=` ms) lists listening sessions.
  An app can send its own with `POST /api/sessions`, as `{"sessions": [...]}` (each with
  the app's own `id`; sending an id again replaces it). The server then stops estimating
  for that device. A book in a folder on the phone rather than on the server is sent as
  `ext_` and 24 hex digits, with its `title` and `author` (see docs/app-integration.md),
  so that listening counts in the stats too. For other devices it estimates. The apps upload progress when
  playback pauses, so the stretch between two uploads is counted as listening, and
  joined to the session before it if playback resumed within ten minutes. Jumps that
  playback could not have covered in the time (seeks, a book marked finished) count for
  nothing, so those figures lean low.
- **Collections and playlists:** `GET`/`POST /api/collections` and
  `PATCH`/`DELETE /api/collections/{id}`, with `name`, `description` and `bookIds`.
  Collections are shared, and only admins change them. Each person sees only the books
  in them they may see. `/api/playlists` works the same way for each user's own
  playlists.
- **Single sign-on:** `GET /api/oidc` says whether it is on. `GET /api/oidc/start` takes
  `?challenge=` (PKCE S256, made by the caller), `?redirect=kithara://…` for an app, and
  `?device=`. It goes through the provider and back, and ends at the page or app with a
  one-time `code`. `POST /api/oidc/exchange` with `code` and `verifier` returns a
  token, the same as `/api/auth`. To link an existing account, `POST /api/oidc/link`
  (signed in) returns a one-time `code` to pass to start as `&link=`, from the same
  browser (a cookie ties the two, so a code sent to someone else links nobody); `DELETE
  /api/me/oidc` unlinks it, and `GET /api/me` says `sso: true` when linked. Admins set it up with `GET`/`PUT /api/settings/oidc`;
  the secret is never sent back.
- `GET /api/stats?tzOffset=MINUTES` (minutes east of UTC; days begin at local midnight)
  sums those sessions: total time, time per day, per book, days listened, current and
  longest streak, books started and finished.
- `GET /api/libraries` and `GET /api/library?library=NAME`, as above. For admins each
  library also carries its `path`, `fixed` (set on the command line) and the `error`
  from its last scan, if any.
- **Libraries (admin):** `POST /api/libraries` with `path` (as the server sees it) and an
  optional `name` adds one and scans it; `DELETE /api/libraries/{name}` removes one added
  that way (`409` for one from the command line). `GET /api/fs?path=` lists the folders
  in a folder on the server, for picking one.
- Failed sign-ins are limited to 10 per address and 30 per user name in 15 minutes;
  past that, `POST /api/auth` answers `429` with `Retry-After`. Devices already signed in
  are unaffected, and so are addresses that have signed in to that account before: the
  per-account limit doesn't apply to them, so a stranger can't lock the owner out. Behind a reverse proxy, pass `--trust-proxy` (or
  `KITHARA_TRUST_PROXY=1`) so the limit applies per client, not to the proxy; leave it off
  otherwise, or clients could choose their own address.
- `POST /api/auth` also returns the user's `role`. `GET /api/me` returns the signed-in
  account (`name`, `role`, `libraries`, `devices`).
- **Devices:** `GET /api/devices` lists the caller's signed-in devices (`id`, `name`,
  `createdAt`, `lastSeenAt`, `current`); `DELETE /api/devices/{id}` signs one out. Admins
  can pass `?user=NAME` to act on someone else's devices. Tokens are never listed.
- **Users (admin):** `GET /api/users`; `POST /api/users` with `username`, `password` and
  optionally `role` and `libraries`; `PATCH /api/users/{name}` with any of `password`,
  `role` and `libraries` (`[]` means all libraries); `DELETE /api/users/{name}`.
- **Library access:** a user limited to some libraries gets `404` for books outside them
  on every route, and those books are left out of `/api/library` and `/api/libraries`.
  Admin-only routes answer `403` to plain users.
- **Download:** `GET /api/books/{bookId}/download` sends the whole book as a zip: its
  files under their paths in the book folder (so disc folders stay apart), plus its cover.
  `POST /api/books/{bookId}/download-link` returns a `url` for the same zip that needs no
  Authorization header for 10 minutes, for browsers and system download managers. Links
  are signed with a key held only in memory, so a restart voids them. So do a password
  change and signing out the device that asked for the link.
- **Streaming:** `POST /api/books/{bookId}/stream-link` returns signed `files[].url`s
  that play without an Authorization header for 12 hours (for an `<audio>` element).
  `/audio/...` and `/api/books/{id}/download` accept the same `?u=&d=&exp=&sig=` links.
- `PUT /api/me/password` with `current` and `new` changes your own password; every other
  device is signed out, and the response carries a fresh `token` for this one.
- **Admin:** `PUT /api/libraries/{name}/files?path=Author/Title/file.mp3` (raw body)
  uploads a file (audio, pictures, .opf/.json/.txt; `409` if a file of that name and
  size exists, `422` if a different one does, unless `&overwrite=1`); `PUT`/`DELETE /api/books/{id}/cover` (raw picture body);
  `PUT /api/books/{id}/chapters` with `chapters: [{title, startMs}]` (`[]` goes back to
  the files' chapters); `PUT /api/books/{id}/metadata?rescan=0` saves without rescanning,
  for batches; `GET /api/problems`; `GET`/`PUT /api/settings` (`name`,
  `rescanMinutes`; kept in `settings.json`, overriding `--name`/`--rescan`);
  `GET /api/backup` (a zip); `GET /api/activity?days=30`.
- **Backups (admin):** `GET /api/backups` (settings, the folder, the last result and the
  backups kept), `PUT /api/backups/settings` (`daily`, `hour`, `keep`, `dir`),
  `POST /api/backups` (one now), `GET`/`DELETE /api/backups/{name}`.
- **Notifications (admin):** `GET`/`POST /api/hooks` (`url`, `name`, `format` json, ntfy or
  discord, `events`; none means all), `DELETE /api/hooks/{id}`,
  `POST /api/hooks/{id}/test`.
- **Plugins (admin):** `GET`/`POST /api/plugins` (`url`, `secret`; added only if it answers
  as a plugin), `PATCH /api/plugins/{id}` (`url`, `secret`, `enabled`, `search` and
  `download` as everyone or admins, `sendUser`, `settings`), `POST /api/plugins/{id}/check`,
  `DELETE /api/plugins/{id}`. Secrets are never returned. See docs/server-plugins.md.
- **Search (feature `pluginSearch`):** `GET /api/search/sources` lists what the user may
  search; `GET /api/search?source=&q=&page=` searches one; `GET
  /api/search/{source}/results/{id}` shows one result; covers come through the server.
  The web page shows Search in the sidebar when there is a source.
- **Downloads (from a source):** `POST /api/downloads` (`source`, `id`, `library`), `GET
  /api/downloads` (yours; an admin's, everyone's), `DELETE /api/downloads/{id}`. The
  server moves the files into the library as Author/Title and rescans. Plugins fill a
  folder in `KITHARA_INCOMING` (`/incoming` in the image), which they must share with the
  server. Webhook events `download.finished` and `download.failed`.
- **Chapter names (admin):** `GET /api/books/{id}/chapter-names` suggests names from the
  transcript (`index`, `current`, `suggested`, `generic`); save them with
  `PUT /api/books/{id}/chapters`.
- **Files (admin):** `POST /api/books/{id}/files/tags`, `POST /api/books/{id}/files/merge`
  (`deleteOriginals`), `GET /api/files/jobs`, `DELETE /api/files/jobs/{id}` (a waiting one).
- How the apps can use all of this: [docs/app-integration.md](docs/app-integration.md).
- Plugins that add searchable sources: [docs/server-plugins.md](docs/server-plugins.md) (the
  design), [docs/writing-a-server-plugin.md](docs/writing-a-server-plugin.md) (how to write
  one), and the examples in [plugins/](plugins): LibriVox's public-domain audiobooks
  (`ghcr.io/philcharitou/kithara-plugin-librivox`), a one-file Python plugin, and a checker.
- **Metadata (admin):** `GET /api/books/{bookId}/match?provider=audible|openlibrary|google`
  searches by the book's own title and author, or by `title`, `author`, `asin` (Audible)
  and `region` (Audible: us, uk, ca, au, de, fr, it, es, in, jp). Each result is a set of
  metadata fields plus `coverUrl`. `PUT /api/books/{bookId}/metadata` with a result,
  or with fields typed by hand, saves them (replacing whatever was saved before) and
  fetches `coverUrl` if one is given. A body with only `coverUrl` changes just the
  cover. `DELETE` on the same path forgets both. Either way the server rescans and
  answers with the updated book, whose `updatedAt` has moved so devices pick it up.
- Audio at `/audio/{bookId}/{index}` and covers at `/covers/{bookId}` need the bearer
  token and support ranges and `HEAD`.

## Licence

MIT.
