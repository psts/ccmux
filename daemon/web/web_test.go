package web

import (
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func get(t *testing.T, path, ifNoneMatch string) *http.Response {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, req)
	return rec.Result()
}

func TestBuildNamesTheFiles(t *testing.T) {
	if !regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(Build) {
		t.Fatalf("Build = %q, want 12 hex digits", Build)
	}
	if hashFiles(Files) != Build {
		t.Fatal("the same files hashed twice gave two builds")
	}
}

func TestBuildJSSaysTheBuild(t *testing.T) {
	resp := get(t, "/build.js", "")
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"`+Build+`"`) {
		t.Fatalf("GET /build.js = %d %q, want 200 naming %s", resp.StatusCode, body, Build)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("Content-Type = %q, want javascript", ct)
	}
}

// A framed lens would let another page steal a click on "Allow once".
func TestNoPageMayFrameTheLens(t *testing.T) {
	for _, path := range []string{"/", "/threads.html", "/nothing-here"} {
		for _, etag := range []string{"", `"` + Build + `"`} {
			h := get(t, path, etag).Header
			if h.Get("Content-Security-Policy") != "frame-ancestors 'none'" || h.Get("X-Frame-Options") != "DENY" {
				t.Errorf("GET %s (If-None-Match %q): headers %v", path, etag, h)
			}
		}
	}
}

// A browser that already holds this build is told so in a 304, on the shell
// files, the page itself and build.js alike; one holding another build gets
// the bytes.
func TestUnchangedBuildIsA304(t *testing.T) {
	etag := `"` + Build + `"`
	for _, p := range []string{"/", "/threads.js", "/build.js"} {
		resp := get(t, p, etag)
		if resp.StatusCode != http.StatusNotModified {
			t.Errorf("GET %s with the current ETag = %d, want 304", p, resp.StatusCode)
		}
		if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
			t.Errorf("GET %s Cache-Control = %q, want no-cache", p, cc)
		}
	}
	if resp := get(t, "/threads.js", `"older"`); resp.StatusCode != http.StatusOK {
		t.Errorf("GET /threads.js with an old ETag = %d, want 200", resp.StatusCode)
	}
}

// Build is also every file's ETag, so a change it misses is a deploy no
// browser ever fetches: a one-byte edit of the same length, and a rename,
// must each give a new build. A set that only moved nothing keeps its build.
func TestBuildFollowsEveryByte(t *testing.T) {
	base := fstest.MapFS{"app.js": {Data: []byte("let a = 1;")}, "style.css": {Data: []byte("b{}")}}
	edited := fstest.MapFS{"app.js": {Data: []byte("let a = 2;")}, "style.css": {Data: []byte("b{}")}}
	renamed := fstest.MapFS{"app2.js": {Data: []byte("let a = 1;")}, "style.css": {Data: []byte("b{}")}}
	same := fstest.MapFS{"style.css": {Data: []byte("b{}")}, "app.js": {Data: []byte("let a = 1;")}}
	if hashFiles(base) == hashFiles(edited) {
		t.Error("a same-length edit kept the build")
	}
	if hashFiles(base) == hashFiles(renamed) {
		t.Error("a rename kept the build")
	}
	if hashFiles(base) != hashFiles(same) {
		t.Error("the same files gave another build")
	}
}

// The page is at "/", and addresses it had before lead there with their
// query kept: saved links, the installed app and notifications already on
// phones name /threads.html, and a browser left on the deleted terminal page
// reloads onto /old.html.
func TestOldAddressesLeadToThePage(t *testing.T) {
	body, _ := io.ReadAll(get(t, "/", "").Body)
	if !strings.Contains(string(body), `src="/threads.js"`) {
		t.Error("the page is not at /")
	}
	for from, want := range map[string]string{
		"/threads.html":                     "/",
		"/threads.html?s=x":                 "/?s=x",
		"/threads.html?ws=a%20b&new=thread": "/?ws=a%20b&new=thread",
		"/old.html?w=g&ws=x":                "/?w=g&ws=x",
	} {
		for _, etag := range []string{"", `"` + Build + `"`} {
			resp := get(t, from, etag)
			if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != want {
				t.Errorf("GET %s = %d to %q, want 302 to %q", from, resp.StatusCode, resp.Header.Get("Location"), want)
			}
		}
	}
	for _, gone := range []string{"/terminal", "/app.js", "/vendor/xterm.js"} {
		if code := get(t, gone, "").StatusCode; code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", gone, code)
		}
	}
}

// loadedFiles is every file the page uses: index.html itself, what it loads,
// what its manifest and the service worker name, and the service worker,
// which push.js registers.
func loadedFiles(t *testing.T) []string {
	t.Helper()
	read := func(name string) []byte {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	page := matches(`(?:src|href)="/([^"]+)"`, read("index.html"))
	icons := append(matches(`"src"\s*:\s*"/([^"]+)"`, read("threads.webmanifest")), matches(`"/(icons/[^"]+)"`, read("sw.js"))...)
	if len(page) < 60 || len(icons) < 4 {
		t.Fatalf("found %d page paths and %d icons; the patterns no longer match the files", len(page), len(icons))
	}
	if !strings.Contains(string(read("push.js")), `register("/sw.js")`) {
		t.Fatal("push.js no longer registers /sw.js")
	}
	return append(append([]string{"index.html", "sw.js"}, page...), icons...)
}

// Every file the page uses is embedded and served, stamped with the build: a
// browser revalidates it by that ETag on every load. Catches a name left out
// of go:embed, which opens blank only on a deployed daemon.
func TestEveryPageFileIsServed(t *testing.T) {
	for _, p := range loadedFiles(t) {
		if p == "index.html" {
			p = "" // the file server sends /index.html to /
		}
		resp := get(t, "/"+p, "")
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET /%s = %d", p, resp.StatusCode)
		}
		if tag := resp.Header.Get("ETag"); tag != `"`+Build+`"` {
			t.Errorf("GET /%s ETag = %s, want the build", p, tag)
		}
	}
	if code := get(t, "/no-such-file.js", "").StatusCode; code != http.StatusNotFound {
		t.Errorf("a missing file answered %d; the check above would pass on anything", code)
	}
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	// A relative path would slip past the pattern and 404 only in a browser.
	if rel := matches(`(?:src|href)="([^/"#][^"]*)"`, html); len(rel) != 0 {
		t.Errorf("index.html loads by relative path, which nothing checks: %v", rel)
	}
}

// Nothing is embedded, or lies in the folder, that the page does not use: a
// file nobody loads is dead code that still ships and still reads as live.
func TestNoFileIsDead(t *testing.T) {
	used := loadedFiles(t)
	err := fs.WalkDir(Files, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !slices.Contains(used, p) {
			t.Errorf("%s is embedded and the page does not load it", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	onDisk, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range onDisk {
		// Tests and the Go package itself are not the page's; testdata is a folder.
		if f.IsDir() || strings.HasSuffix(f.Name(), "_test.js") || strings.HasSuffix(f.Name(), ".go") {
			continue
		}
		if !slices.Contains(used, f.Name()) {
			t.Errorf("%s is in daemon/web and the page does not load it", f.Name())
		}
	}
}

// The page installs as an app that opens on it. Its id is still the address
// the page had before it moved to "/": a browser knows an installed app by its
// id, so another one would leave people's Threads app behind. (The app
// installed from the old terminal page, id "/", starts at "/" too.)
func TestThePageInstallsAsTheThreadsApp(t *testing.T) {
	var app struct {
		ID       string `json:"id"`
		StartURL string `json:"start_url"`
	}
	resp := get(t, "/threads.webmanifest", "")
	if err := json.NewDecoder(resp.Body).Decode(&app); err != nil {
		t.Fatal(err)
	}
	if app.StartURL != "/" || app.ID != "/threads.html" {
		t.Errorf("manifest start_url %q id %q, want / and /threads.html", app.StartURL, app.ID)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/manifest+json" {
		t.Errorf("manifest Content-Type = %q", ct)
	}
}

func matches(pattern string, b []byte) []string {
	var out []string
	for _, m := range regexp.MustCompile(pattern).FindAllSubmatch(b, -1) {
		out = append(out, string(m[1]))
	}
	return out
}
