package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"
	"sync"
	"testing"
	"time"
)

// Many devices at once, some with clocks well off, saving progress, bookmarking,
// keeping playlists and reporting listening, while an admin rescans, retitles books and
// makes collections. Nothing may be lost to a race: every bookmark, playlist, session
// and collection made (and not deleted) is there at the end, each book's progress is
// the newest record the server accepted, and no request fails.
func TestManyDevicesAtOnce(t *testing.T) {
	ts, _, _, _ := twoLibraryServer(t)
	type device struct {
		user, name, token string
		offset            time.Duration // how far its clock is off
		sendsAt           bool          // sends sentAt (apps from 0.9.2 on)
		books             []string
	}
	var devices []*device
	offsets := []time.Duration{0, -time.Hour, 3 * time.Minute, 2 * time.Hour, -40 * time.Second, 0}
	for i, off := range offsets {
		// Old apps without sentAt keep their clocks right, as the rest of the protocol
		// assumes; a clock far off is only fair to ask of one that sends sentAt.
		d := &device{user: "phil", name: fmt.Sprintf("phone%d", i), offset: off, sendsAt: i%2 == 1 || off.Abs() > 4*time.Minute}
		if !d.sendsAt && off > 0 {
			d.offset = 0
		}
		devices = append(devices, d)
	}
	devices = append(devices, &device{user: "kid", name: "tablet", sendsAt: true, offset: -10 * time.Minute},
		&device{user: "kid", name: "ipod"})
	for _, d := range devices {
		pw := map[string]string{"phil": "correct horse", "kid": "battery staple"}[d.user]
		d.token = loginAs(t, ts, d.user, pw, d.name)
		for _, b := range catalogueOf(t, ts, d.token, "").Books {
			d.books = append(d.books, b.ID)
		}
	}
	admin := devices[0].token

	type accepted struct {
		user string
		p    Progress
	}
	var (
		mu         sync.Mutex
		saved      []accepted
		bookmarks  = map[string]*Bookmark{} // id -> the bookmark, nil once deleted
		owner      = map[string]string{}    // bookmark id -> user
		playlists  = map[string][]string{}
		sessions   = map[string]string{} // id -> user
		collection = map[string]bool{}
	)
	fail := func(what string, code int, body []byte) {
		t.Errorf("%s: %d %s", what, code, body)
	}

	var wg sync.WaitGroup
	for n, d := range devices {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rnd := rand.New(rand.NewSource(int64(n)))
			var mine []Bookmark
			var myLists []string // playlists
			clock := func() int64 { return time.Now().Add(d.offset).UnixMilli() }
			for i := 0; i < 60; i++ {
				book := d.books[rnd.Intn(len(d.books))]
				switch op := rnd.Intn(10); {
				case op < 5: // progress
					at := clock()
					p := Progress{PositionMs: int64(rnd.Intn(100000)), UpdatedAt: at, Finished: rnd.Intn(8) == 0}
					if d.sendsAt {
						p.SentAt = at
					}
					res, body := call(t, ts, "PUT", "/api/progress/"+book, d.token, p)
					switch res.StatusCode {
					case 200:
						var got Progress
						json.Unmarshal(body, &got)
						mu.Lock()
						saved = append(saved, accepted{d.user, got})
						mu.Unlock()
					case 409:
					default:
						fail("progress", res.StatusCode, body)
					}
				case op < 7: // a bookmark, or one taken away
					if len(mine) > 0 && rnd.Intn(3) == 0 {
						b := mine[0]
						mine = mine[1:]
						res, body := call(t, ts, "DELETE", "/api/bookmarks/"+b.BookID+"/"+b.ID, d.token, nil)
						if res.StatusCode != 200 && res.StatusCode != 204 {
							fail("bookmark delete", res.StatusCode, body)
							continue
						}
						mu.Lock()
						bookmarks[b.ID] = nil
						mu.Unlock()
						continue
					}
					res, body := call(t, ts, "POST", "/api/bookmarks/"+book, d.token, Bookmark{PositionMs: int64(i * 1000), Label: d.name})
					if res.StatusCode != 201 {
						fail("bookmark", res.StatusCode, body)
						continue
					}
					var b Bookmark
					json.Unmarshal(body, &b)
					mine = append(mine, b)
					mu.Lock()
					bookmarks[b.ID], owner[b.ID] = &b, d.user
					mu.Unlock()
				case op < 9: // playlists: make one, change one, or drop one
					switch {
					case len(myLists) == 0 || rnd.Intn(3) == 0:
						res, body := call(t, ts, "POST", "/api/playlists", d.token, map[string]any{"name": fmt.Sprintf("%s %d", d.name, i), "bookIds": []string{book}})
						if res.StatusCode != 201 {
							fail("playlist", res.StatusCode, body)
							continue
						}
						var l BookList
						json.Unmarshal(body, &l)
						myLists = append(myLists, l.ID)
						mu.Lock()
						playlists[d.user+"/"+l.ID] = []string{book}
						mu.Unlock()
					case rnd.Intn(4) == 0:
						id := myLists[0]
						myLists = myLists[1:]
						res, body := call(t, ts, "DELETE", "/api/playlists/"+id, d.token, nil)
						if res.StatusCode != 200 && res.StatusCode != 204 {
							fail("playlist delete", res.StatusCode, body)
							continue
						}
						mu.Lock()
						delete(playlists, d.user+"/"+id)
						mu.Unlock()
					default:
						id := myLists[rnd.Intn(len(myLists))]
						ids := []string{book, d.books[rnd.Intn(len(d.books))]}
						if ids[0] == ids[1] {
							ids = ids[:1]
						}
						res, body := call(t, ts, "PATCH", "/api/playlists/"+id, d.token, map[string]any{"bookIds": ids})
						if res.StatusCode != 200 {
							fail("playlist edit", res.StatusCode, body)
							continue
						}
						mu.Lock()
						playlists[d.user+"/"+id] = ids
						mu.Unlock()
					}
				default: // listening
					id := fmt.Sprintf("%s-%d", d.name, i)
					end := clock()
					s := ListeningSession{ID: id, BookID: book, StartedAt: end - 60000, EndedAt: end, EndPositionMs: 60000, ListenedMs: 60000}
					batch := map[string]any{"sessions": []ListeningSession{s}}
					if d.sendsAt {
						batch["sentAt"] = clock()
					}
					res, body := call(t, ts, "POST", "/api/sessions", d.token, batch)
					if res.StatusCode != 200 {
						fail("sessions", res.StatusCode, body)
						continue
					}
					mu.Lock()
					sessions[id] = d.user
					mu.Unlock()
				}
			}
		}()
	}
	// The admin, meanwhile: rescans, retitles, collections.
	wg.Add(1)
	go func() {
		defer wg.Done()
		books := devices[0].books
		for i := 0; i < 25; i++ {
			var res, body = call(t, ts, "POST", "/api/rescan", admin, nil)
			if res.StatusCode >= 300 {
				fail("rescan", res.StatusCode, body)
			}
			res, body = call(t, ts, "PUT", "/api/books/"+books[i%len(books)]+"/metadata", admin, MatchCandidate{Title: fmt.Sprintf("Title %d", i)})
			if res.StatusCode != 200 {
				fail("metadata", res.StatusCode, body)
			}
			res, body = call(t, ts, "POST", "/api/collections", admin, map[string]any{"name": fmt.Sprintf("Shelf %d", i), "bookIds": []string{books[i%len(books)]}})
			if res.StatusCode != 201 {
				fail("collection", res.StatusCode, body)
				continue
			}
			var l BookList
			json.Unmarshal(body, &l)
			mu.Lock()
			collection[l.ID] = true
			mu.Unlock()
		}
	}()
	wg.Wait()
	if t.Failed() {
		return
	}
	if len(saved) < 100 || len(bookmarks) < 20 || len(sessions) < 20 {
		t.Fatalf("too little went through to tell: %d saves, %d bookmarks, %d sessions", len(saved), len(bookmarks), len(sessions))
	}

	for _, user := range []string{"phil", "kid"} {
		var token string
		for _, d := range devices {
			if d.user == user {
				token = d.token
			}
		}
		// Progress: each book's record is the newest the server took.
		newest := map[string]Progress{}
		for _, a := range saved {
			if a.user == user && a.p.UpdatedAt >= newest[a.p.BookID].UpdatedAt {
				newest[a.p.BookID] = a.p
			}
		}
		var prog struct{ Progress []Progress }
		_, body := call(t, ts, "GET", "/api/progress", token, nil)
		json.Unmarshal(body, &prog)
		got := map[string]Progress{}
		for _, p := range prog.Progress {
			got[p.BookID] = p
		}
		for id, want := range newest {
			g := got[id]
			if g.UpdatedAt != want.UpdatedAt || g.PositionMs != want.PositionMs || g.Finished != want.Finished {
				t.Errorf("%s's progress on %s: %+v, but the newest taken was %+v", user, id, g, want)
			}
		}
		// Bookmarks: all those made and not deleted, and none deleted.
		var bms struct{ Bookmarks []Bookmark }
		_, body = call(t, ts, "GET", "/api/bookmarks", token, nil)
		json.Unmarshal(body, &bms)
		have := map[string]bool{}
		for _, b := range bms.Bookmarks {
			have[b.ID] = true
			if was, ok := bookmarks[b.ID]; ok && was == nil {
				t.Errorf("%s: a deleted bookmark is back: %s", user, b.ID)
			}
		}
		// Playlists: each there, with its last edit.
		var pls struct{ Playlists []BookList }
		_, body = call(t, ts, "GET", "/api/playlists", token, nil)
		json.Unmarshal(body, &pls)
		gotLists := map[string][]string{}
		for _, l := range pls.Playlists {
			gotLists[user+"/"+l.ID] = l.BookIDs
		}
		for key, ids := range playlists {
			if key[:len(user)+1] != user+"/" {
				continue
			}
			g, ok := gotLists[key]
			if !ok {
				t.Errorf("playlist %s lost", key)
			} else if fmt.Sprint(g) != fmt.Sprint(ids) {
				t.Errorf("playlist %s: %v, last set to %v", key, g, ids)
			}
			delete(gotLists, key)
		}
		for key := range gotLists {
			t.Errorf("playlist %s: deleted, or never made, but there", key)
		}
		// Sessions: every one reported.
		var ss struct{ Sessions []ListeningSession }
		_, body = call(t, ts, "GET", "/api/sessions", token, nil)
		json.Unmarshal(body, &ss)
		gotS := map[string]bool{}
		for _, s := range ss.Sessions {
			gotS[s.ID] = true
		}
		var lost []string
		for id, u := range sessions {
			if u == user && !gotS[id] {
				lost = append(lost, id)
			}
		}
		sort.Strings(lost)
		if len(lost) > 0 {
			t.Errorf("%s: %d sessions lost: %v", user, len(lost), lost)
		}
		for id, b := range bookmarks {
			if b != nil && owner[id] == user && !have[id] {
				t.Errorf("%s: bookmark %s lost", user, id)
			}
		}
	}
	// Collections: every one made.
	var cols struct{ Collections []BookList }
	_, body := call(t, ts, "GET", "/api/collections", admin, nil)
	json.Unmarshal(body, &cols)
	got := map[string]bool{}
	for _, c := range cols.Collections {
		got[c.ID] = true
	}
	for id := range collection {
		if !got[id] {
			t.Errorf("collection %s lost", id)
		}
	}
	if n := len(catalogueOf(t, ts, admin, "").Books); n != len(devices[0].books) {
		t.Errorf("%d books after it all, was %d", n, len(devices[0].books))
	}
}
