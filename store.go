package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// The wire types, straight from the protocol document.

type Progress struct {
	BookID     string   `json:"bookId"`
	PositionMs int64    `json:"positionMs"`
	UpdatedAt  int64    `json:"updatedAt"`
	Finished   bool     `json:"finished"`
	Speed      *float64 `json:"speed,omitempty"`

	// Kept by the server (clients may send them; the earliest start is kept): when the
	// book was first started, and when it was last finished.
	StartedAt  int64 `json:"startedAt,omitempty"`
	FinishedAt int64 `json:"finishedAt,omitempty"`

	// The device's clock when it sent the record (not stored): the server takes the
	// difference from its own off updatedAt, so every stored time is on one clock.
	SentAt int64 `json:"sentAt,omitempty"`
}

type Bookmark struct {
	ID         string `json:"id"`
	BookID     string `json:"bookId"`
	PositionMs int64  `json:"positionMs"`
	Label      string `json:"label"`
	CreatedAt  int64  `json:"createdAt"`
}

// The accounts and each user's own files, under the data directory:
//
//	users.json               name -> password hash, role, libraries, linked sign-in
//	tokens.json              token -> {user, device, createdAt}
//	users/<name>/progress.json, bookmarks.json, sessions.json, playlists.json
//
// (Each feature keeps its own settings file beside them: settings.json, libraries.json,
// ids-*.json, collections.json, hooks.json, plugins.json, downloads.json, backups.json,
// oidc.json, transcription.json; the README lists them.) Every write goes to a temp file
// and is renamed into place, so a crash mid-write leaves the previous file intact.
type store struct {
	dir    string
	mu     sync.Mutex
	userDB map[string]userRecord  // name -> record
	tokens map[string]tokenRecord // token -> record

	// What users.json and tokens.json looked like when last read or written, so that
	// changes made by the command line while the server runs are picked up.
	usersSeen, tokensSeen fileStamp

	// One lock per user for their own files (progress, bookmarks, sessions), so one
	// user's file work never holds up anyone else's requests.
	userLocks keyedLocks
}

// lockUser locks a user's own files and returns the unlock.
func (s *store) lockUser(name string) func() { return s.userLocks.lock(name) }

// keyedLocks is a lock per key (a user, a book), made on first use.
type keyedLocks struct{ m sync.Map }

func (k *keyedLocks) lock(key string) func() {
	m, _ := k.m.LoadOrStore(key, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// nudge wakes a worker waiting on ch, if it isn't awake already; it never blocks.
func nudge(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// loadJSON reads a settings file at start-up; trouble is logged, and v keeps its zero
// value (or defaults set before).
func loadJSON(path string, v any) {
	if err := readJSON(path, v); err != nil {
		log.Printf("%s: %v", filepath.Base(path), err)
	}
}

type fileStamp struct {
	mod  time.Time
	size int64
}

func stampOf(path string) fileStamp {
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}
	}
	return fileStamp{info.ModTime(), info.Size()}
}

func openStore(dir string) (*store, error) {
	if err := os.MkdirAll(filepath.Join(dir, "users"), 0o755); err != nil {
		return nil, err
	}
	s := &store{dir: dir}
	if err := s.reload(); err != nil {
		return nil, err
	}
	if err := s.migrateRoles(); err != nil {
		return nil, err
	}
	return s, nil
}

// reload reads users.json and tokens.json if they changed since last seen; the caller
// holds s.mu (or owns s outright).
func (s *store) reload() error {
	up, tp := filepath.Join(s.dir, "users.json"), filepath.Join(s.dir, "tokens.json")
	if st := stampOf(up); st != s.usersSeen || s.userDB == nil {
		db := map[string]userRecord{}
		if err := readJSON(up, &db); err != nil {
			return err
		}
		s.userDB, s.usersSeen = db, st
	}
	if st := stampOf(tp); st != s.tokensSeen || s.tokens == nil {
		tokens := map[string]tokenRecord{}
		if err := readJSON(tp, &tokens); err != nil {
			return err
		}
		s.tokens, s.tokensSeen = tokens, st
	}
	return nil
}

// lockFresh takes s.mu with users and tokens up to date. A file that will not read
// (half-written by hand) leaves what was there before.
func (s *store) lockFresh() {
	s.mu.Lock()
	if err := s.reload(); err != nil {
		log.Printf("users and tokens: %v", err)
	}
}

func (s *store) saveUsers() error {
	p := filepath.Join(s.dir, "users.json")
	err := writeJSON(p, s.userDB)
	s.usersSeen = stampOf(p)
	return err
}

func (s *store) saveTokens() error {
	p := filepath.Join(s.dir, "tokens.json")
	err := writeJSON(p, s.tokens)
	s.tokensSeen = stampOf(p)
	return err
}

// ------------------------------------------------------------------ progress

func (s *store) progressPath(user string) string {
	return filepath.Join(s.dir, "users", user, "progress.json")
}

func (s *store) bookmarksPath(user string) string {
	return filepath.Join(s.dir, "users", user, "bookmarks.json")
}

func (s *store) allProgress(user string) ([]Progress, error) {
	defer s.lockUser(user)()
	m := map[string]Progress{}
	if err := readJSON(s.progressPath(user), &m); err != nil {
		return nil, err
	}
	out := make([]Progress, 0, len(m))
	for _, p := range m {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BookID < out[j].BookID })
	return out, nil
}

// maxClockAhead is how far in the future a device's clock may say it is. Beyond it the
// device's time is not believed: a phone set a day ahead would otherwise win every
// last-write-wins comparison for a day, and no other device could move its position.
const maxClockAhead = 5 * 60 * 1000

// putProgress applies last-write-wins on updatedAt. It returns the record now stored
// and whether the incoming one was accepted (false means the caller should answer 409).
// An accepted record also adds to the user's listening sessions; token says which
// device it came from.
func (s *store) putProgress(user, token string, in Progress) (Progress, bool, error) {
	device := s.tokenInfo(token)
	defer s.lockUser(user)()
	m := map[string]Progress{}
	if err := readJSON(s.progressPath(user), &m); err != nil {
		return Progress{}, false, err
	}
	now := time.Now().UnixMilli()
	if in.UpdatedAt > now+maxClockAhead {
		in.UpdatedAt = now // a clock running ahead: the record is as of now
	}
	cur, had := m[in.BookID]
	// A record stored from such a clock before this check existed doesn't block newer ones.
	if had && in.UpdatedAt < cur.UpdatedAt && cur.UpdatedAt <= now+maxClockAhead {
		return cur, false, nil
	}
	if in.PositionMs < 0 {
		in.PositionMs = 0
	}
	for _, t := range []int64{cur.StartedAt, in.StartedAt} {
		if t > 0 && (in.StartedAt == 0 || t < in.StartedAt) {
			in.StartedAt = t
		}
	}
	if in.StartedAt == 0 && (in.PositionMs > 0 || in.Finished) {
		in.StartedAt = in.UpdatedAt
	}
	switch {
	case !in.Finished:
		in.FinishedAt = 0
	case in.FinishedAt > 0:
	case cur.Finished && cur.FinishedAt > 0:
		in.FinishedAt = cur.FinishedAt
	default:
		in.FinishedAt = in.UpdatedAt
	}
	m[in.BookID] = in
	if err := writeJSON(s.progressPath(user), m); err != nil {
		return Progress{}, false, err
	}
	if had && !device.Reports {
		if err := s.recordListening(user, device.Device, cur, in); err != nil {
			log.Printf("sessions for %s: %v", user, err)
		}
	}
	return in, true, nil
}

func (s *store) deleteProgress(user, bookID string) error {
	defer s.lockUser(user)()
	m := map[string]Progress{}
	if err := readJSON(s.progressPath(user), &m); err != nil {
		return err
	}
	delete(m, bookID)
	return writeJSON(s.progressPath(user), m)
}

// ------------------------------------------------------------------ bookmarks

func (s *store) allBookmarks(user string) ([]Bookmark, error) {
	defer s.lockUser(user)()
	var list []Bookmark
	if err := readJSON(s.bookmarksPath(user), &list); err != nil {
		return nil, err
	}
	if list == nil {
		list = []Bookmark{}
	}
	return list, nil
}

const maxBookmarks = 2000

var errTooManyBookmarks = errors.New("too many bookmarks; delete some first")

// clip shortens s to at most n characters.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// addBookmark stores a bookmark, or returns the existing one when the same
// (bookId, positionMs, createdAt) was posted before, so retries never duplicate.
func (s *store) addBookmark(user string, b Bookmark) (Bookmark, error) {
	defer s.lockUser(user)()
	var list []Bookmark
	if err := readJSON(s.bookmarksPath(user), &list); err != nil {
		return Bookmark{}, err
	}
	for _, cur := range list {
		if cur.BookID == b.BookID && cur.PositionMs == b.PositionMs && cur.CreatedAt == b.CreatedAt {
			return cur, nil
		}
	}
	if len(list) >= maxBookmarks {
		return Bookmark{}, errTooManyBookmarks
	}
	b.ID = "bm_" + newID()
	b.Label = clip(b.Label, 200)
	if b.CreatedAt == 0 {
		b.CreatedAt = time.Now().UnixMilli()
	}
	list = append(list, b)
	return b, writeJSON(s.bookmarksPath(user), list)
}

// deleteBookmark reports whether the bookmark existed.
func (s *store) deleteBookmark(user, bookID, id string) (bool, error) {
	defer s.lockUser(user)()
	var list []Bookmark
	if err := readJSON(s.bookmarksPath(user), &list); err != nil {
		return false, err
	}
	kept := list[:0]
	found := false
	for _, cur := range list {
		if cur.ID == id && cur.BookID == bookID {
			found = true
			continue
		}
		kept = append(kept, cur)
	}
	if !found {
		return false, nil
	}
	return true, writeJSON(s.bookmarksPath(user), kept)
}

// ------------------------------------------------------------------ files

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// Nothing here writes an empty file, so one is damage (a crash before the data
	// reached the disk): an error, rather than a users.json read as "no users".
	if len(strings.TrimSpace(string(data))) == 0 {
		return fmt.Errorf("%s is empty", filepath.Base(path))
	}
	return json.Unmarshal(data, v)
}

func writeJSON(path string, v any) error {
	return writeJSONFile(path, v, "  ")
}

// writeJSONCompact is writeJSON without the indentation, for the large files only the
// server reads (the probe cache, sessions, transcripts, queues).
func writeJSONCompact(path string, v any) error {
	return writeJSONFile(path, v, "")
}

// writeJSONFile writes v as JSON without HTML escaping: these files are never HTML,
// and escaping turns each < in a label into six bytes.
func writeJSONFile(path string, v any, indent string) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", indent)
	if err := enc.Encode(v); err != nil {
		return err
	}
	return writeAtomic(path, buf.Bytes())
}

// writeAtomic writes data to path through replaceFile, readable by the server alone.
func writeAtomic(path string, data []byte) error {
	return replaceFile(path, filepath.Base(path)+".*.tmp", 0o600, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

// replaceFile has fill write a temporary file of its own (named by pattern, beside path),
// flushes it to the disk and renames it into place: a crash or a power cut leaves the
// previous file intact, and two writers never share a half-written one.
func replaceFile(path, pattern string, perm os.FileMode, fill func(io.Writer) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), pattern)
	if err != nil {
		return err
	}
	if perm != 0o600 { // CreateTemp's own
		err = f.Chmod(perm)
	}
	if err == nil {
		err = fill(f)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = renameOver(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// renameOver puts a finished file in place of another. On Windows that fails while
// anything has the old file open (a backup reading it, a request loading it, a virus
// scanner): it is tried again for a moment rather than failing the save.
func renameOver(from, to string) error {
	err := os.Rename(from, to)
	for try := 0; err != nil && runtime.GOOS == "windows" && try < 20; try++ {
		time.Sleep(25 * time.Millisecond)
		err = os.Rename(from, to)
	}
	return err
}
