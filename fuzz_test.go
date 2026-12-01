package main

import (
	"bytes"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// Fuzz tests for what comes from outside: names from downloads and plugins, files a user
// or a download brings (metadata.json, .opf), upload paths, and what goes on to ffmpeg
// and into headers. `go test` runs the seeds; `go test -fuzz FuzzX` looks further.

// A folder made from a title stays one plain folder, of a size every file system takes.
func FuzzFolderName(f *testing.F) {
	for _, s := range []string{"Salt & Starlight", "../../etc", "a/b\\c:d", " . ", "..", "CON", "東京物語", "\x00\xff\xfe", strings.Repeat("é", 300)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := folderName(s, "Book")
		switch {
		case got == "" || got == "." || got == "..":
			t.Fatalf("%q: %q", s, got)
		case strings.ContainsAny(got, "/\\\x00"):
			t.Fatalf("%q: %q has a separator", s, got)
		case !utf8.ValidString(got) || len(got) > 200 || utf8.RuneCountInString(got) > 120:
			t.Fatalf("%q: %q is too long or not UTF-8", s, got)
		case got != strings.Trim(got, " ."):
			t.Fatalf("%q: %q ends in a space or dot", s, got)
		}
	})
}

// A download's name can't break out of the header it is sent in.
func FuzzContentDisposition(f *testing.F) {
	for _, s := range []string{"book.zip", "a\"b.zip", "x\r\nSet-Cookie: y", "東京.zip", "%41;filename=evil"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		h := contentDisposition(s)
		if strings.ContainsAny(h, "\r\n\x00") {
			t.Fatalf("%q: a line break in %q", s, h)
		}
		rest, ok := strings.CutPrefix(h, `attachment; filename="`)
		plain, ext, ok2 := strings.Cut(rest, `"; filename*=UTF-8''`)
		if !ok || !ok2 || strings.ContainsAny(plain, `"\`) || strings.ContainsAny(ext, `"; `) {
			t.Fatalf("%q: %q", s, h)
		}
		if back, err := url.PathUnescape(ext); err != nil || back != s {
			t.Fatalf("%q: filename* says %q", s, back)
		}
	})
}

// Tags and chapter titles written for ffmpeg read back as the same tags: a title can't
// add a tag or a chapter of its own.
func FuzzFFMetadata(f *testing.F) {
	f.Add("Salt & Starlight", "Opening")
	f.Add("a=b;c#d\\e", "x\ny=z")
	f.Add("x\x00\n[CHAPTER]\nTIMEBASE=1/1", "t\rartist=me")
	f.Fuzz(func(t *testing.T, title, chapter string) {
		out := ffmetadata(map[string]string{"title": title, "artist": "A"}, []Chapter{{Title: chapter, StartMs: 0, EndMs: 1000}})
		tags, chapters := readFFMetadata(out)
		wantTitle := strings.TrimSpace(strings.ReplaceAll(title, "\x00", ""))
		if tags["title"] != wantTitle || tags["artist"] != "A" || len(tags) != map[bool]int{true: 1, false: 2}[wantTitle == ""] {
			t.Fatalf("title %q: read back %q from\n%s", title, tags, out)
		}
		if len(chapters) != 1 || chapters[0] != strings.ReplaceAll(chapter, "\x00", "") {
			t.Fatalf("chapter %q: read back %q from\n%s", chapter, chapters, out)
		}
	})
}

// readFFMetadata reads an FFMETADATA1 file as ffmpeg does (libavformat/ffmetadec.c): a
// line ends at a newline or a NUL byte, unless escaped with a backslash; a line that
// starts with ; or # is a comment; [CHAPTER] starts a chapter. It answers the global
// tags and each chapter's title.
func readFFMetadata(s string) (map[string]string, []string) {
	tags := map[string]string{}
	var chapters []string
	inChapter := false
	for len(s) > 0 {
		var line strings.Builder
		escaped := false
		i := 0
		for ; i < len(s); i++ {
			c := s[i]
			if escaped {
				line.WriteByte(c)
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '\n' || c == 0 {
				break
			}
			line.WriteByte(c)
		}
		s = s[min(i+1, len(s)):]
		l := line.String()
		switch {
		case l == "" || l[0] == ';' || l[0] == '#':
		case l == "[CHAPTER]":
			inChapter = true
			chapters = append(chapters, "")
		default:
			k, v, _ := strings.Cut(l, "=")
			if inChapter {
				if k == "title" {
					chapters[len(chapters)-1] = v
				}
			} else {
				tags[k] = v
			}
		}
	}
	return tags, chapters
}

// A book's metadata.json or .opf, however odd, gives sizes the server can keep and
// numbers that are numbers.
func FuzzMetadataFiles(f *testing.F) {
	f.Add([]byte(`{"title":"T","authors":["A"],"series":["S #2"],"chapters":[{"start":0,"end":1,"title":"c"}]}`))
	f.Add([]byte(`<package><metadata><dc:title>T</dc:title><meta name="calibre:series_index" content="NaN"/></metadata></package>`))
	f.Add([]byte(`{"seriesIndex":1e400,"series":"S #Inf"}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, m := range []bookMeta{parseABSMetadata(data), parseOPF(data)} {
			clipMeta(&m)
			if m.SeriesIndex != nil && (math.IsNaN(*m.SeriesIndex) || math.IsInf(*m.SeriesIndex, 0)) {
				t.Fatalf("series index %v", *m.SeriesIndex)
			}
			for _, s := range []string{m.Title, m.Author, m.Series, m.Narrator} {
				if utf8.RuneCountInString(s) > 500 {
					t.Fatalf("%d characters kept", utf8.RuneCountInString(s))
				}
			}
			// What reaches a book is clamped to it (scan.go): in order, inside it, forward.
			chs := clampChapters(m.Chapters, 60000)
			for i, c := range chs {
				if c.EndMs <= c.StartMs || c.EndMs > 60000 || i > 0 && c.StartMs < chs[i-1].StartMs {
					t.Fatalf("chapter %+v", c)
				}
			}
		}
	})
}

// A plugin's text is one plain line of at most n characters.
func FuzzPlain(f *testing.F) {
	for _, s := range []string{"<b>Bold</b> &amp; plain", "a\x00b\nc", "&lt;script&gt;", "<!-- x -->y", "\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := plain(s, 50)
		if utf8.RuneCountInString(got) > 50 || strings.ContainsFunc(got, func(r rune) bool { return r < 0x20 || r == 0x7f }) || got != strings.TrimSpace(got) {
			t.Fatalf("%q: %q", s, got)
		}
		if p := paragraphs(s, 50); utf8.RuneCountInString(p) > 50 {
			t.Fatalf("%q: paragraphs %q", s, p)
		}
	})
}

// A plugin's cover address becomes one on this server, or nothing: never a link to
// somewhere else, or to anything but http(s).
func FuzzCoverLink(f *testing.F) {
	s := &server{linkKey: []byte("key")}
	for _, u := range []string{"https://example.com/c.jpg", "javascript:alert(1)", "//evil.com/x", "file:///etc/passwd", "http://[::1]/x", " https://a.b/c "} {
		f.Add("librivox", u)
	}
	f.Fuzz(func(t *testing.T, source, raw string) {
		got := s.coverLink(source, raw)
		if got == "" {
			return
		}
		want := "/api/search/" + url.PathEscape(source) + "/cover?"
		if !strings.HasPrefix(got, want) {
			t.Fatalf("%q %q: %q", source, raw, got)
		}
		q, err := url.ParseQuery(strings.TrimPrefix(got, want))
		u, err2 := url.Parse(q.Get("u"))
		if err != nil || err2 != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			t.Fatalf("%q: let through %q", raw, q.Get("u"))
		}
	})
}

// A chapter name from what was heard is one per mark, whatever was heard.
func FuzzChapterNames(f *testing.F) {
	f.Add("Chapter One. The Storm|Chapter 2|chapter three: in which|Epilogue", 4)
	f.Add("chapter 99999999999999999999|part -1|", 3)
	f.Fuzz(func(t *testing.T, heard string, n int) {
		if n < 0 || n > 50 {
			return
		}
		h := strings.Split(heard, "|")
		existing := make([]string, len(h))
		for i := range existing {
			existing[i] = fmt.Sprintf("Track %d", i+1)
		}
		if got := resolveChapterNames(h, existing); len(got) != len(h) {
			t.Fatalf("%d names for %d marks", len(got), len(h))
		}
	})
}

// An upload goes inside the library it was sent to, whatever path it claims.
func FuzzUploadPath(f *testing.F) {
	if !haveFFprobe() {
		f.Skip("ffprobe not on PATH")
	}
	base := f.TempDir()
	books, data := filepath.Join(base, "books"), filepath.Join(base, "data")
	os.MkdirAll(books, 0o755)
	st, err := openStore(data)
	if err != nil {
		f.Fatal(err)
	}
	st.setPassword("phil", "correct horse")
	lib := newLibraries([]libSpec{{Name: "Audiobooks", Path: books}}, data)
	lib.rescan()
	ts := httptest.NewServer(newServer(st, lib, "Fuzz"))
	f.Cleanup(ts.Close)
	token := ""
	{
		req, _ := http.NewRequest("POST", ts.URL+"/api/auth", strings.NewReader(`{"username":"phil","password":"correct horse","device":"fuzz"}`))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			f.Fatal(err)
		}
		var buf bytes.Buffer
		buf.ReadFrom(res.Body)
		res.Body.Close()
		token = strings.Split(strings.Split(buf.String(), `"token":"`)[1], `"`)[0]
	}
	for _, p := range []string{"A/B/part 1.mp3", "../outside.mp3", "..\\outside.mp3", "/abs.mp3", "A/./../../x.mp3", "%2e%2e/x.mp3", "A/..%2fx.mp3", "C:\\x.mp3", "A/ /x.mp3", "A/.../x.mp3"} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p string) {
		req, _ := http.NewRequest("PUT", ts.URL+"/api/libraries/Audiobooks/files?path="+url.QueryEscape(p), strings.NewReader("ID3"))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode >= 500 {
			t.Fatalf("%q: %d", p, res.StatusCode)
		}
		// Nothing outside books, but the server's own data folder.
		filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && !within(path, books) && !within(path, data) {
				t.Fatalf("%q wrote %s", p, path)
			}
			return nil
		})
	})
}
