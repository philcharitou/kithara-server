package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A merge whose parts can't all be moved aside leaves the book as it was.
func TestMergeSwapRollsBack(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"01.mp3", "02.mp3"} {
		os.WriteFile(filepath.Join(dir, n), []byte(n), 0o644)
	}
	out := filepath.Join(dir, ".kithara-merge-1.m4b")
	os.WriteFile(out, []byte("merged"), 0o644)
	b := &Book{dir: dir, Files: []File{{Name: "01.mp3", path: filepath.Join(dir, "01.mp3")}, {Name: "02.mp3", path: filepath.Join(dir, "02.mp3")}}}
	// .originals is a file, so the parts have nowhere to go.
	os.WriteFile(filepath.Join(dir, ".originals"), nil, 0o644)
	srv := &server{lib: &library{}}
	if _, _, err := srv.swapInMerged(b, out, "Book"); err == nil {
		t.Fatal("the swap went ahead")
	}
	for _, n := range []string{"01.mp3", "02.mp3"} {
		if data, _ := os.ReadFile(filepath.Join(dir, n)); string(data) != n {
			t.Fatalf("%s is not as it was", n)
		}
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("the merged file was left behind")
	}

	// And when it can, the parts go to .originals and the merged file takes their place.
	os.Remove(filepath.Join(dir, ".originals"))
	os.WriteFile(out, []byte("merged"), 0o644)
	final, moved, err := srv.swapInMerged(b, out, "Book")
	if err != nil || filepath.Base(final) != "Book.m4b" || len(moved) != 2 {
		t.Fatalf("swap: %v %s %v", err, final, moved)
	}
	if _, err := os.Stat(filepath.Join(dir, ".originals", "02.mp3")); err != nil {
		t.Fatal("a part isn't in .originals")
	}
	// A second merge of parts with the same names: they go beside the first merge's
	// originals, and it is theirs that are answered (what "delete originals" removes).
	for _, n := range []string{"01.mp3", "02.mp3"} {
		os.WriteFile(filepath.Join(dir, n), []byte("new "+n), 0o644)
	}
	os.WriteFile(out, []byte("merged again"), 0o644)
	_, moved, err = srv.swapInMerged(b, out, "Book")
	if err != nil || moved[1][1] == filepath.Join(dir, ".originals", "02.mp3") {
		t.Fatalf("second swap: %v %v", err, moved)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, ".originals", "02.mp3")); string(data) != "02.mp3" {
		t.Fatal("the first merge's original was replaced")
	}
}

// "Reset to library" forgets the details and cover, but not edited chapters.
func TestResetKeepsChapters(t *testing.T) {
	ts, _, _, _ := twoLibraryServer(t)
	admin := loginAs(t, ts, "phil", "correct horse", "laptop")
	b := bookNamed(t, catalogueOf(t, ts, admin, "").Books, "Salt and Starlight")
	call(t, ts, "PUT", "/api/books/"+b.ID+"/chapters", admin, map[string]any{"chapters": []map[string]any{
		{"title": "Opening", "startMs": 0}, {"title": "Second half", "startMs": b.DurationMs / 2}}})
	call(t, ts, "PUT", "/api/books/"+b.ID+"/metadata", admin, MatchCandidate{Title: "Salt & Starlight"})
	_, body := call(t, ts, "DELETE", "/api/books/"+b.ID+"/metadata", admin, nil)
	var got Book
	json.Unmarshal(body, &got)
	if got.Title == "Salt & Starlight" || len(got.Chapters) != 2 || got.Chapters[0].Title != "Opening" {
		t.Fatalf("after the reset: %q, %+v", got.Title, got.Chapters)
	}
}

// Libraries whose names differ only in what the file name can't hold keep their own ids;
// a library's ids file from before carries over.
func TestIdsFilesPerLibrary(t *testing.T) {
	data := t.TempDir()
	a := (&library{dataDir: data}).newRoot(libSpec{Name: "Sci-Fi", Path: t.TempDir()}, false)
	b := (&library{dataDir: data}).newRoot(libSpec{Name: "Sci Fi", Path: t.TempDir()}, false)
	c := (&library{dataDir: data}).newRoot(libSpec{Name: "Книги", Path: t.TempDir()}, false)
	d := (&library{dataDir: data}).newRoot(libSpec{Name: "Дети", Path: t.TempDir()}, false)
	if a.idsPath == b.idsPath || c.idsPath == d.idsPath {
		t.Fatalf("shared ids files: %s %s %s %s", a.idsPath, b.idsPath, c.idsPath, d.idsPath)
	}
	writeJSON(filepath.Join(data, "ids-kids.json"), map[string]string{"Gruffalo": "0123456789ab"})
	k := (&library{dataDir: data}).newRoot(libSpec{Name: "Kids", Path: t.TempDir()}, false)
	if k.ids["Gruffalo"] != "0123456789ab" || !k.idsDirty {
		t.Fatalf("the old ids file wasn't carried over: %v", k.ids)
	}
}

// A book that read before but can't now is kept as it was, not dropped; a sidecar that
// can't be read isn't replaced by a new id.
func TestBooksKeptThroughReadErrors(t *testing.T) {
	_, srv, _, _ := twoLibraryServer(t)
	b := *srv.lib.book(bookNamed(t, srv.lib.snapshot().Books, "Salt and Starlight").ID)
	// Its first part turns unreadable as audio (a half-copied file, a failing disk).
	os.WriteFile(b.Files[0].path, []byte("not audio any more"), 0o644)
	srv.lib.rescan()
	if got := srv.lib.book(b.ID); got == nil || got.DurationMs != b.DurationMs {
		t.Fatalf("the book was dropped or changed: %+v", got)
	}
	if !strings.Contains(problemsText(srv), "Salt and Starlight") {
		t.Fatalf("no problem reported: %s", problemsText(srv))
	}

	// The cartographer's sidecar can't be read (here: it became a folder).
	c := bookNamed(t, srv.lib.snapshot().Books, "The Cartographer's Daughter")
	side := filepath.Join(srv.lib.book(c.ID).dir, sidecarName)
	os.Remove(side)
	os.Mkdir(side, 0o755)
	srv.lib.rescan()
	if got := srv.lib.book(c.ID); got == nil {
		t.Fatal("the book got a new id")
	}
	if fi, err := os.Stat(side); err != nil || !fi.IsDir() {
		t.Fatal("the unreadable sidecar was replaced")
	}
}

func problemsText(srv *server) string {
	srv.lib.mu.RLock()
	defer srv.lib.mu.RUnlock()
	var out []string
	for _, r := range srv.lib.roots {
		for _, p := range r.problems {
			out = append(out, p.Path+": "+p.Error)
		}
	}
	return strings.Join(out, "\n")
}

// Doing one chapter again leaves the rest of a stretch done as one piece done.
func TestWithoutStretch(t *testing.T) {
	whole := []transcribed{{StartMs: 0, EndMs: 600000, Status: statusDone, Model: "small"}}
	got := withoutStretch(whole, 200000, 300000)
	if len(got) != 2 || got[0].EndMs != 200000 || got[1].StartMs != 300000 || got[1].EndMs != 600000 {
		t.Fatalf("split: %+v", got)
	}
	if got := withoutStretch(whole, 0, 600000); len(got) != 0 {
		t.Fatalf("all of it: %+v", got)
	}
	if got := withoutStretch(whole, 700000, 800000); len(got) != 1 {
		t.Fatalf("elsewhere: %+v", got)
	}
}

// A session re-sent after the device signed in again replaces itself, not doubles.
func TestSessionResentWithNewToken(t *testing.T) {
	ts, _, st, _ := twoLibraryServer(t)
	first := loginAs(t, ts, "kid", "battery staple", "tablet")
	b := catalogueOf(t, ts, first, "").Books[0]
	now := time.Now().UnixMilli()
	ls := ListeningSession{ID: "a7", BookID: b.ID, StartedAt: now - 600000, EndedAt: now - 300000, ListenedMs: 300000}
	call(t, ts, "POST", "/api/sessions", first, map[string]any{"sessions": []ListeningSession{ls}})
	second := loginAs(t, ts, "kid", "battery staple", "tablet")
	ls.EndedAt, ls.ListenedMs = now, 600000
	call(t, ts, "POST", "/api/sessions", second, map[string]any{"sessions": []ListeningSession{ls}})
	list, _ := st.sessions("kid", "", 0)
	if len(list) != 1 || list[0].ListenedMs != 600000 {
		t.Fatalf("sessions: %+v", list)
	}
}

// A removed user's listening is never handed to a new account of the same name, and
// the last admin can't be removed, even as the only user.
func TestRemovedUsersStayRemoved(t *testing.T) {
	_, _, st, data := twoLibraryServer(t)
	writeJSON(filepath.Join(data, "users", "kid", "progress.json"), map[string]Progress{"x": {BookID: "x", PositionMs: 5}})
	if err := st.removeUser("kid"); err != nil {
		t.Fatal(err)
	}
	// A request under way at the removal writes its file after it.
	writeJSON(filepath.Join(data, "users", "kid", "progress.json"), map[string]Progress{"y": {BookID: "y", PositionMs: 7}})
	if err := st.addUser("kid", "a new password"); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.allProgress("kid"); len(got) != 0 {
		t.Fatalf("the new kid has the old one's progress: %+v", got)
	}
	if err := st.removeUser("phil"); err != errLastAdmin {
		t.Fatalf("removing the last admin: %v", err)
	}
}

// A backup folder inside the data folder is refused: each backup would hold the last.
func TestBackupFolderNotInData(t *testing.T) {
	ts, _, _, data := twoLibraryServer(t)
	admin := loginAs(t, ts, "phil", "correct horse", "laptop")
	inside, _ := filepath.Abs(filepath.Join(data, "users", "phil"))
	if res, body := call(t, ts, "PUT", "/api/backups/settings", admin, BackupSettings{Hour: 3, Keep: 7, Dir: inside}); res.StatusCode != 400 {
		t.Fatalf("a folder in the data folder: %d %s", res.StatusCode, body)
	}
}

// NaN and Inf series numbers from a book's files are refused: JSON can't hold them, and
// one would stop the whole catalogue being written.
func TestNoNaNInTheCatalogue(t *testing.T) {
	for _, s := range []string{"NaN", "nan", "Inf", "-Infinity", "+inf"} {
		if p := parseIndex(s); p != nil {
			t.Errorf("parseIndex(%q) = %v", s, *p)
		}
	}
	if p := parseIndex("2.5"); p == nil || *p != 2.5 {
		t.Error("2.5 was refused")
	}
	_, srv, _, _ := twoLibraryServer(t)
	b := bookNamed(t, srv.lib.snapshot().Books, "Salt and Starlight")
	dir := srv.lib.book(b.ID).dir
	os.WriteFile(filepath.Join(dir, "metadata.json"), []byte(`{"title":"Salt","series":["Stars #NaN"],"description":"`+strings.Repeat("x", 3<<20)+`"}`), 0o644)
	if err := srv.lib.rescan(); err != nil {
		t.Fatalf("rescan: %v", err)
	}
	got := srv.lib.book(b.ID)
	if got.Title != "Salt" || got.SeriesIndex != nil || len(got.Description) > maxTagLen {
		t.Fatalf("the book: %q %v %d", got.Title, got.SeriesIndex, len(got.Description))
	}
}

// A playlist saved by someone who can't see some of its books just now keeps them.
func TestPlaylistKeepsHiddenBooks(t *testing.T) {
	ts, _, st, _ := twoLibraryServer(t)
	admin := loginAs(t, ts, "phil", "correct horse", "laptop")
	all := catalogueOf(t, ts, admin, "").Books
	gruffalo := bookNamed(t, all, "Gruffalo")
	salt := bookNamed(t, all, "Salt and Starlight")
	st.setLibraries("kid", nil) // for now, the kid sees everything
	kid := loginAs(t, ts, "kid", "battery staple", "tablet")
	_, body := call(t, ts, "POST", "/api/playlists", kid, map[string]any{"name": "Car", "bookIds": []string{salt.ID, gruffalo.ID}})
	var pl BookList
	json.Unmarshal(body, &pl)
	st.setLibraries("kid", []string{"kids"}) // Audiobooks taken away for a while
	if res, _ := call(t, ts, "PATCH", "/api/playlists/"+pl.ID, kid, map[string]any{"bookIds": []string{gruffalo.ID}}); res.StatusCode != 200 {
		t.Fatalf("saving the playlist: %d", res.StatusCode)
	}
	st.setLibraries("kid", nil)
	_, body = call(t, ts, "GET", "/api/playlists", kid, nil)
	var lists struct{ Playlists []BookList }
	json.Unmarshal(body, &lists)
	if len(lists.Playlists) != 1 || len(lists.Playlists[0].BookIDs) != 2 {
		t.Fatalf("after saving while Salt was out of sight: %s", body)
	}
}

func TestEnvBool(t *testing.T) {
	for v, want := range map[string]bool{"1": true, "true": true, "Yes": true, "on": true, "0": false, "false": false, "": false, "no": false} {
		t.Setenv("KITHARA_TEST_BOOL", v)
		if got := envBool("KITHARA_TEST_BOOL"); got != want {
			t.Errorf("%q: %v", v, got)
		}
	}
}

// A webhook that is down holds up only itself; Discord messages ping nobody.
func TestHooksDontHoldEachOtherUp(t *testing.T) {
	got := make(chan map[string]any, 4)
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		got <- m
	}))
	defer good.Close()
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer dead.Close()
	h := newHooks(t.TempDir())
	h.list = []Hook{{ID: "dead", URL: dead.URL, Format: "json"}, {ID: "discord", URL: good.URL, Format: "discord"}}
	srv := &server{hooks: h, settings: &settingsBox{}}
	srv.notify(eventBookAdded, "@everyone Dune is here", nil)
	select {
	case m := <-got:
		am, _ := m["allowed_mentions"].(map[string]any)
		if parse, ok := am["parse"].([]any); !ok || len(parse) != 0 {
			t.Fatalf("mentions allowed: %v", m)
		}
	case <-time.After(3 * time.Second): // the dead hook's retries take 10 s
		t.Fatal("the working hook waited behind the dead one")
	}
}

// A library removed and added back under another name keeps its books' ids, even
// where they can't hold a .kithara-id.
func TestReaddedLibraryKeepsIds(t *testing.T) {
	data, books := t.TempDir(), testLibrary(t)
	lib := newLibraries([]libSpec{{Name: "Old name", Path: books}}, data)
	lib.rescan()
	before := map[string]string{}
	for _, b := range lib.snapshot().Books {
		before[b.Title] = b.ID
	}
	// The lone file at the top has only its path record.
	if before["Loose Book"] == "" {
		t.Fatalf("no loose book: %v", before)
	}
	again := newLibraries([]libSpec{{Name: "New name", Path: books}}, data)
	again.rescan()
	for _, b := range again.snapshot().Books {
		if before[b.Title] != b.ID {
			t.Errorf("%s: id %s, was %s", b.Title, b.ID, before[b.Title])
		}
	}
}
