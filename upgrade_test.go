package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testdata/upgrade/<version> is a server of that version as a user left it: a library
// with a retitled book, a cover set by hand, chapters renamed, two files merged into
// one, progress on two devices, bookmarks, collections and playlists, listening
// sessions, a transcript, settings and hooks; then, in expected/, what that server
// answered the apps. This version, started on that data and those folders, must answer
// the same (more is fine: new fields come with new versions).
//
// The fixtures are made by running each old version for real: testdata/upgrade/make.sh.
func TestUpgradeKeepsEverything(t *testing.T) {
	if !haveFFprobe() {
		t.Skip("ffprobe not on PATH")
	}
	versions, _ := filepath.Glob("testdata/upgrade/v*")
	if len(versions) == 0 {
		t.Fatal("no fixtures")
	}
	for _, dir := range versions {
		t.Run(filepath.Base(dir), func(t *testing.T) { checkUpgrade(t, dir) })
	}
}

func checkUpgrade(t *testing.T, fixture string) {
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS(fixture)); err != nil {
		t.Fatal(err)
	}
	ts, lib := serveFixture(t, filepath.Join(root, "data"), filepath.Join(root, "books"))
	var tokens map[string]string
	readFixture(t, fixture, "tokens", &tokens)
	// Devices stay signed in, and a device signed out stays out.
	if res, _ := call(t, ts, "GET", "/api/me", tokens["revoked"], nil); res.StatusCode != 401 {
		t.Errorf("a revoked device: %d", res.StatusCode)
	}
	compareToFixture(t, ts, fixture, tokens, false)
	// And again after a second scan, as the server does every so often.
	if err := lib.rescan(); err != nil {
		t.Fatal(err)
	}
	compareToFixture(t, ts, fixture, tokens, false)
}

// A backup from that upgraded server, restored on another machine (as deploy.sh
// --restore does: unzipped into an empty data folder) with the books copied to a
// different place, keeps it all too. Only the devices sign in again: tokens aren't in a
// backup.
func TestBackupRestoreKeepsEverything(t *testing.T) {
	if !haveFFprobe() {
		t.Skip("ffprobe not on PATH")
	}
	fixture := "testdata/upgrade/v0.9.1"
	old := t.TempDir()
	if err := os.CopyFS(old, os.DirFS(fixture)); err != nil {
		t.Fatal(err)
	}
	ts, _ := serveFixture(t, filepath.Join(old, "data"), filepath.Join(old, "books"))
	var tokens map[string]string
	readFixture(t, fixture, "tokens", &tokens)
	res, zipped := call(t, ts, "GET", "/api/backup", tokens["phil"], nil)
	if res.StatusCode != 200 {
		t.Fatalf("backup: %d", res.StatusCode)
	}

	// The new machine: the backup unzipped, the book folders copied over elsewhere.
	elsewhere := t.TempDir()
	data, books := filepath.Join(elsewhere, "kithara data"), filepath.Join(elsewhere, "My Books")
	zr, err := zip.NewReader(bytes.NewReader(zipped), int64(len(zipped)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		dst := filepath.Join(data, filepath.FromSlash(f.Name))
		os.MkdirAll(filepath.Dir(dst), 0o755)
		rc, _ := f.Open()
		raw, _ := io.ReadAll(rc)
		rc.Close()
		if err := os.WriteFile(dst, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.CopyFS(books, os.DirFS(filepath.Join(old, "books"))); err != nil {
		t.Fatal(err)
	}
	ts2, _ := serveFixture(t, data, books)
	if res, _ := call(t, ts2, "GET", "/api/me", tokens["phil"], nil); res.StatusCode != 401 {
		t.Errorf("a token from the old server: %d", res.StatusCode)
	}
	fresh := map[string]string{
		"phil": loginAs(t, ts2, "phil", "correct horse", "phone"),
		"kid":  loginAs(t, ts2, "kid", "battery staple", "tablet"),
	}
	compareToFixture(t, ts2, fixture, fresh, true)
}

// serveFixture starts this version on a data folder and the two libraries in books.
func serveFixture(t *testing.T, data, books string) (*httptest.Server, *library) {
	t.Helper()
	st, err := openStore(data)
	if err != nil {
		t.Fatal(err)
	}
	lib := newLibraries([]libSpec{
		{Name: "Audiobooks", Path: filepath.Join(books, "Audiobooks")},
		{Name: "Kids", Path: filepath.Join(books, "Kids")},
	}, data)
	if err := lib.rescan(); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(newServer(st, lib, "Old Shelf")) // the --name it ran with
	t.Cleanup(ts.Close)
	return ts, lib
}

// compareToFixture asks ts what the old server was asked, and reports what is missing
// or different. restored: devices have signed in afresh, so their count may differ.
func compareToFixture(t *testing.T, ts *httptest.Server, fixture string, tokens map[string]string, restored bool) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(fixture, "expected", "*.json"))
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		who, what, _ := strings.Cut(name, "-")
		token := map[string]string{"phil": tokens["phil"], "admin": tokens["phil"], "kid": tokens["kid"], "salt": tokens["phil"]}[who]
		path := "/api/" + what
		switch {
		case token == "": // tokens.json, covers.json
			continue
		case who == "salt":
			path = "/api/books/" + saltID(t, fixture) + "/transcript"
		}
		res, body := call(t, ts, "GET", path, token, nil)
		if res.StatusCode != 200 {
			t.Errorf("%s: %d %s", path, res.StatusCode, body)
			continue
		}
		var was, now any
		readFixture(t, fixture, name, &was)
		json.Unmarshal(body, &now)
		switch {
		case what == "backups": // the backups themselves aren't in the fixture
			was, now = was.(map[string]any)["settings"], now.(map[string]any)["settings"]
		case restored && what == "users":
			for _, l := range [][]any{was.(map[string]any)["users"].([]any), now.(map[string]any)["users"].([]any)} {
				for _, u := range l {
					delete(u.(map[string]any), "devices")
				}
			}
		case restored && what == "me":
			delete(was.(map[string]any), "devices")
		}
		for _, d := range keeps(name, "", was, now) {
			t.Errorf("%s (as %s): %s", path, who, d)
		}
	}
	// Covers are the same pictures, byte for byte, and books without one still have none.
	var covers map[string]string
	readFixture(t, fixture, "covers", &covers)
	for id, sum := range covers {
		res, body := call(t, ts, "GET", "/covers/"+id, tokens["phil"], nil)
		if sum == emptySHA {
			if res.StatusCode == 200 {
				t.Errorf("book %s gained a cover", id)
			}
		} else {
			h := sha256.Sum256(body)
			if hex.EncodeToString(h[:]) != sum {
				t.Errorf("book %s: its cover changed (%d bytes)", id, len(body))
			}
		}
	}
}

var emptySHA = hex.EncodeToString(func() []byte { h := sha256.Sum256(nil); return h[:] }())

func readFixture(t *testing.T, fixture, name string, v any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixture, "expected", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func saltID(t *testing.T, fixture string) string {
	var cat Catalogue
	readFixture(t, fixture, "phil-library", &cat)
	return bookNamed(t, cat.Books, "Salt & Starlight").ID
}

// keeps lists what of was is missing or different in now. Objects may gain keys; lists
// of things with ids are matched by id (order aside), other lists by place.
func keeps(file, at string, was, now any) []string {
	switch w := was.(type) {
	case map[string]any:
		n, ok := now.(map[string]any)
		if !ok {
			return []string{fmt.Sprintf("%s: was an object, now %v", at, now)}
		}
		var out []string
		for k, wv := range w {
			nv, ok := n[k]
			if !ok {
				out = append(out, fmt.Sprintf("%s.%s: gone (was %v)", at, k, wv))
				continue
			}
			if mayChange(file, at+"."+k, wv, nv) {
				continue
			}
			out = append(out, keeps(file, at+"."+k, wv, nv)...)
		}
		return out
	case []any:
		n, ok := now.([]any)
		if !ok {
			return []string{fmt.Sprintf("%s: was a list, now %v", at, now)}
		}
		if len(n) != len(w) {
			return []string{fmt.Sprintf("%s: %d items, was %d", at, len(n), len(w))}
		}
		byID := map[string]any{} // nil when ids repeat (two files both "track 01.m4b")
		for _, x := range n {
			if id := idOf(x); id != "" {
				if _, twice := byID[id]; twice {
					byID = nil
					break
				}
				byID[id] = x
			}
		}
		var out []string
		for i, wv := range w {
			nv := n[i]
			if id := idOf(wv); id != "" && byID != nil {
				if nv, ok = byID[id]; !ok {
					out = append(out, fmt.Sprintf("%s: %s gone", at, id))
					continue
				}
			}
			out = append(out, keeps(file, fmt.Sprintf("%s[%d]", at, i), wv, nv)...)
		}
		return out
	default:
		if fmt.Sprint(was) != fmt.Sprint(now) {
			return []string{fmt.Sprintf("%s: %v, was %v", at, now, was)}
		}
		return nil
	}
}

func idOf(v any) string {
	m, _ := v.(map[string]any)
	for _, k := range []string{"id", "bookId", "name"} {
		if s, ok := m[k].(string); ok {
			return s
		}
	}
	return ""
}

// mayChange is what may honestly differ after an upgrade: times that may only move
// forward (the files' times are the checkout's, not the old server's), and figures
// that depend on today's date.
func mayChange(file, at string, was, now any) bool {
	switch at[strings.LastIndex(at, ".")+1:] {
	case "updatedAt", "lastScan":
		if !strings.HasSuffix(file, "-library") && !strings.HasSuffix(file, "-libraries") {
			return false
		}
		w, _ := was.(float64)
		n, _ := now.(float64)
		return n >= w
	case "currentStreakDays":
		return strings.HasSuffix(file, "-stats")
	case "path", "dir": // where the test put the fixture
		return true
	case "events": // the kinds of event a hook can ask for: more come with new versions
		w, _ := was.([]any)
		n, _ := now.([]any)
		if file != "admin-hooks" || at != ".events" || len(n) < len(w) {
			return false
		}
		have := map[string]bool{}
		for _, e := range n {
			have[fmt.Sprint(e)] = true
		}
		for _, e := range w {
			if !have[fmt.Sprint(e)] {
				return false
			}
		}
		return true
	}
	return false
}
