package main

import (
	"encoding/json"
	"testing"
	"time"
)

// A device whose clock runs ahead can't lock every other device out of a book's position.
func TestProgressClockAhead(t *testing.T) {
	ts, _, st, _ := twoLibraryServer(t)
	phone := loginAs(t, ts, "phil", "correct horse", "phone")
	b := bookNamed(t, catalogueOf(t, ts, phone, "").Books, "Salt and Starlight")
	now := time.Now().UnixMilli()
	tomorrow := now + 24*60*60*1000

	// A phone a day ahead: its record is stored as of now, not as of tomorrow.
	res, body := call(t, ts, "PUT", "/api/progress/"+b.ID, phone, Progress{PositionMs: 5000, UpdatedAt: tomorrow})
	var stored Progress
	json.Unmarshal(body, &stored)
	if res.StatusCode != 200 || stored.UpdatedAt > time.Now().UnixMilli() {
		t.Fatalf("a record from tomorrow: %d %+v", res.StatusCode, stored)
	}
	// So a laptop with a right clock, a minute later, moves it on.
	res, _ = call(t, ts, "PUT", "/api/progress/"+b.ID, phone, Progress{PositionMs: 9000, UpdatedAt: time.Now().UnixMilli() + 1})
	if res.StatusCode != 200 {
		t.Fatalf("a later record after a clock ahead: %d", res.StatusCode)
	}
	// A little ahead (under five minutes) is believed, as phones' clocks differ a little.
	soon := time.Now().UnixMilli() + 60*1000
	_, body = call(t, ts, "PUT", "/api/progress/"+b.ID, phone, Progress{PositionMs: 9500, UpdatedAt: soon})
	json.Unmarshal(body, &stored)
	if stored.UpdatedAt != soon {
		t.Fatalf("a minute ahead was changed: %+v", stored)
	}

	// A record stored from tomorrow before this check (an older server) doesn't block.
	m := map[string]Progress{}
	readJSON(st.progressPath("phil"), &m)
	m[b.ID] = Progress{BookID: b.ID, PositionMs: 1000, UpdatedAt: tomorrow}
	writeJSON(st.progressPath("phil"), m)
	res, body = call(t, ts, "PUT", "/api/progress/"+b.ID, phone, Progress{PositionMs: 7000, UpdatedAt: time.Now().UnixMilli()})
	if res.StatusCode != 200 {
		t.Fatalf("a record from tomorrow, stored before: %d %s", res.StatusCode, body)
	}
}

// A device whose clock is off, ahead or behind, sends its clock with the record, and the
// server puts the record on its own clock: an hour slow no longer loses to everyone.
func TestProgressSentAtCorrectsClocks(t *testing.T) {
	ts, _, _, _ := twoLibraryServer(t)
	phone := loginAs(t, ts, "phil", "correct horse", "phone")
	b := bookNamed(t, catalogueOf(t, ts, phone, "").Books, "Salt and Starlight")
	now := time.Now().UnixMilli()
	// The phone saves first, with a right clock.
	call(t, ts, "PUT", "/api/progress/"+b.ID, phone, Progress{PositionMs: 2000, UpdatedAt: now - 1000})
	// A laptop an hour slow listens on, a second later by its own clock's reckoning.
	slow := now - 60*60*1000
	res, body := call(t, ts, "PUT", "/api/progress/"+b.ID, phone, Progress{PositionMs: 4000, UpdatedAt: slow, SentAt: slow})
	var stored Progress
	json.Unmarshal(body, &stored)
	if res.StatusCode != 200 || stored.PositionMs != 4000 || stored.UpdatedAt < now-1000 || stored.SentAt != 0 {
		t.Fatalf("the slow laptop's save: %d %+v", res.StatusCode, stored)
	}
	// Listening synced late keeps its age: a record from 10 minutes before it was sent.
	res, _ = call(t, ts, "PUT", "/api/progress/"+b.ID, phone, Progress{PositionMs: 1000, UpdatedAt: slow - 10*60*1000, SentAt: slow})
	if res.StatusCode != 409 {
		t.Fatalf("an older record synced late won: %d", res.StatusCode)
	}
}

// Taking an edit back moves the book's updatedAt forward, as making it did, so apps that
// refresh a book when it moves forward drop the old cover and title.
func TestUndoingAnEditMovesForward(t *testing.T) {
	ts, _, _, _ := twoLibraryServer(t)
	admin := loginAs(t, ts, "phil", "correct horse", "laptop")
	b := bookNamed(t, catalogueOf(t, ts, admin, "").Books, "Salt and Starlight")
	step := func(method, path string, body any) Book {
		t.Helper()
		time.Sleep(15 * time.Millisecond) // file times differ
		res, raw := call(t, ts, method, "/api/books/"+b.ID+path, admin, body)
		if res.StatusCode != 200 {
			t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, raw)
		}
		var got Book
		json.Unmarshal(raw, &got)
		return got
	}
	last := b.UpdatedAt
	forward := func(what string, got Book) {
		t.Helper()
		if got.UpdatedAt <= last {
			t.Fatalf("%s: updatedAt %d, not after %d", what, got.UpdatedAt, last)
		}
		last = got.UpdatedAt
	}
	forward("a new title", step("PUT", "/metadata", MatchCandidate{Title: "Salt & Starlight"}))
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	time.Sleep(15 * time.Millisecond)
	res, raw := put(t, ts, ts.URL, "/api/books/"+b.ID+"/cover", admin, png)
	var withCover Book
	json.Unmarshal(raw, &withCover)
	if res.StatusCode != 200 {
		t.Fatalf("cover: %d", res.StatusCode)
	}
	forward("a new cover", withCover)
	forward("the cover taken away", step("DELETE", "/cover", nil))
	got := step("DELETE", "/metadata", nil)
	forward("the edits taken away", got)
	if got.Title == "Salt & Starlight" {
		t.Fatal("the title edit is still there")
	}
}

// Sessions from a device whose clock runs two hours fast are taken, on the server's clock,
// when it sends sentAt; without it they "end in the future" and are refused.
func TestSessionsSentAtCorrectsClocks(t *testing.T) {
	ts, _, _, _ := twoLibraryServer(t)
	phone := loginAs(t, ts, "phil", "correct horse", "phone")
	b := bookNamed(t, catalogueOf(t, ts, phone, "").Books, "Salt and Starlight")
	ahead := time.Now().UnixMilli() + 2*60*60*1000
	s := ListeningSession{ID: "fast-1", BookID: b.ID, StartedAt: ahead - 60000, EndedAt: ahead, ListenedMs: 60000}
	if res, _ := call(t, ts, "POST", "/api/sessions", phone, map[string]any{"sessions": []ListeningSession{s}}); res.StatusCode != 400 {
		t.Fatalf("a session two hours ahead, no sentAt: %d", res.StatusCode)
	}
	res, body := call(t, ts, "POST", "/api/sessions", phone, map[string]any{"sessions": []ListeningSession{s}, "sentAt": ahead})
	if res.StatusCode != 200 {
		t.Fatalf("with sentAt: %d %s", res.StatusCode, body)
	}
	var got struct{ Sessions []ListeningSession }
	_, body = call(t, ts, "GET", "/api/sessions", phone, nil)
	json.Unmarshal(body, &got)
	now := time.Now().UnixMilli()
	if len(got.Sessions) != 1 || got.Sessions[0].EndedAt > now || got.Sessions[0].EndedAt < now-10000 || got.Sessions[0].EndedAt-got.Sessions[0].StartedAt != 60000 {
		t.Fatalf("stored as %+v, now %d", got.Sessions, now)
	}
}
