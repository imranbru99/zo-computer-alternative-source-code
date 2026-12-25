package app

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imranbru99/zo-computer-alternative-source-code/internal/platform"
	"github.com/imranbru99/zo-computer-alternative-source-code/web"
)

func boot(t *testing.T, site string) (*service, *ctx, http.Handler) {
	t.Helper()
	a, err := platform.New(platform.Config{Addr: "127.0.0.1:1", DataDir: t.TempDir(), BaseURL: "http://panel.test", Secret: "test"}, Brand, web.FS)
	if err != nil {
		t.Fatal(err)
	}
	h, err := parseHost(site, a.Cfg.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	s, err := newService(a, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.DB.Close(); _ = s.disk.Close() })
	return s, person(t, s, "ann"), s.front(a.Handler())
}

func person(t *testing.T, s *service, name string) *ctx {
	t.Helper()
	uid, err := s.a.CreateUser(name, name+"@demo.test", "long-password-1", "user")
	if err != nil {
		t.Fatal(err)
	}
	starter := s.a.Starter
	s.a.Starter = nil
	ws, err := s.a.CreateWorkspace(name, uid)
	s.a.Starter = starter
	if err != nil {
		t.Fatal(err)
	}
	u, _ := s.a.DB.One("SELECT * FROM users WHERE id=?", uid)
	w, _ := s.a.DB.One("SELECT * FROM workspaces WHERE id=?", ws)
	r := httptest.NewRequest("POST", "/", nil)
	return &ctx{App: s.a, User: u, WS: w, Role: "owner", R: r, W: httptest.NewRecorder()}
}

func (s *service) must(t *testing.T, c *ctx, p, text string) Row {
	t.Helper()
	sp, ns, err := where(c, p)
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.save(sp, c.UID(), strings.Join(ns, "/"), []byte(text), -1, "")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (s *service) text(t *testing.T, c *ctx, p string) string {
	t.Helper()
	sp, ns, _ := where(c, p)
	n, err := find(s.a.DB, sp, strings.Join(ns, "/"))
	if err != nil || n == nil {
		return "(nothing)"
	}
	b, err := s.current(n)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func blobsOnDisk(t *testing.T, s *service) int {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(filepath.Join(s.a.Cfg.DataDir, "blobs"), func(_ string, d os.DirEntry, _ error) error {
		if d != nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

var live1 = regexp.MustCompile(`(?i)<\s*/?\s*(script|style|iframe|object|embed|svg|math|form|input|link|meta|base|template|noscript|textarea)|<[^>]*\son\w+\s*=|<[^>]*\s(style|srcdoc|formaction|action|xlink:href)\s*=|(href|src)="\s*(javascript|data|vbscript|file|blob):`)

var (
	quoted = regexp.MustCompile(`"[^"<>]*"`)
	scheme = regexp.MustCompile(`(?i)(href|src)="\s*(javascript|data|vbscript|file|blob):`)
)

// risky looks at tags and attributes. What stands inside quotes is text, except for the scheme of an address.
func risky(h string) bool {
	return scheme.MatchString(h) || live1.MatchString(quoted.ReplaceAllString(h, `""`))
}

var evil = []string{
	`<script>alert(1)</script>`, `<ScRiPt src=//x.example></sCrIpT>`, `<img src=x onerror=alert(1)>`, `<svg onload=alert(1)>`, `<svg><script>alert(1)</script></svg>`, `<a href="javascript:alert(1)">x</a>`, "<a href=\"java\nscript:alert(1)\">x</a>", `<a href="&#106;avascript:alert(1)">x</a>`, `<a href=" javascript:alert(1)">x</a>`, `<a href="data:text/html,<script>alert(1)</script>">x</a>`,
	`<math><mtext><table><mglyph><style><!--</style><img title="--&gt;&lt;img src=1 onerror=alert(1)&gt;">`, `<noscript><p title="</noscript><img src=x onerror=alert(1)>">`, `<iframe srcdoc="<script>alert(1)</script>"></iframe>`, `<form action=/app/x><button>go</button></form>`, `<base href="//evil.example/">`, `<meta http-equiv=refresh content="0;url=//evil.example">`, `<div style="position:fixed;inset:0">x</div>`, `<template><script>alert(1)</script></template>`, `<p title='" onmouseover="alert(1)'>x</p>`, `<img alt='"><script>alert(1)</script>' src=a.png>`, `<textarea></textarea><script>alert(1)</script>`, `<xmp><script>alert(1)</script></xmp>`, `<plaintext><script>`, `<a href="//evil.example">x</a>`, `<a href="\\evil.example">x</a>`, `<img src="https://t.example/p.gif">`, `<b id="C" onclick=x>`, `<!--><script>alert(1)</script>-->`, `<title><script>alert(1)</script></title>`, `<select><style></select><img src=x onerror=alert(1)></style></select>`,
}

func TestCleanDropsLiveContent(t *testing.T) {
	for _, e := range evil {
		for _, l := range []linker{outLinks, siteLinks("/p/x", "a/b.html")} {
			got, _ := Clean(e, l)
			if risky(got) || strings.Contains(got, "evil.example") || strings.Contains(got, "t.example") {
				t.Errorf("%s\n -> %s", e, got)
			}
			if again, _ := Clean(got, func(a string, _ bool) string { return a }); risky(again) {
				t.Errorf("second pass of %s\n -> %s", e, again)
			}
			if h, _ := Markdown("# t\n\n"+e+"\n\n- "+e+"\n\n`"+e+"`\n\n| a |\n| - |\n| "+e+" |", l); risky(h) {
				t.Errorf("markdown %s\n -> %s", e, h)
			}
		}
	}
	for _, m := range []string{"[x](javascript:alert(1))", "![x](javascript:alert(1))", `[x](https://a.example/"onmouseover=alert(1))`, `![" onerror="alert(1)](a.png)`, "[a](data:text/html,x)"} {
		if h, _ := Markdown(m, siteLinks("", "index.md")); risky(h) {
			t.Errorf("%s -> %s", m, h)
		}
	}
	if h, title := Clean(`<title>Hello</title><h1 id=top>Hi</h1><p>a <b>b</b> <a href="sub/x.html#top">x</a></p>`, siteLinks("/p/s", "dir/page.html")); title != "Hello" || h != `<h1 id="u-top">Hi</h1><p>a <b>b</b> <a href="/p/s/dir/sub/x.html#u-top">x</a></p>` {
		t.Error(title, h)
	}
}

func FuzzClean(f *testing.F) {
	for _, e := range evil {
		f.Add(e)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 4000 {
			return
		}
		a, _ := Clean(s, outLinks)
		b, _ := Markdown(s, siteLinks("/p/x", "index.md"))
		for _, h := range []string{a, b} {
			if risky(h) {
				t.Fatalf("%q -> %q", s, h)
			}
		}
	})
}

func TestSiteLinksStayInside(t *testing.T) {
	l := siteLinks("/p/me", "deep/page.html")
	for a, want := range map[string]string{"../x.html": "/p/me/x.html", "../../../../app/files": "/p/me/app/files", "/app/files": "/p/me/app/files", "x y.png": "/p/me/deep/x%20y.png", "./": "/p/me/deep/", "//evil.example/x": "", "https://ok.example/a": "https://ok.example/a", "http:///x": "", "https://u:p@x.example/": "", "": "", "tel:1": "", "a/%2e%2e/%2e%2e/%2e%2e/%2e%2e/app": "/p/me/app"} {
		if got := l(a, false); got != want {
			t.Errorf("%q: %q, want %q", a, got, want)
		}
	}
}

func TestSiteHostRules(t *testing.T) {
	for _, c := range []struct {
		site, panel   string
		ok, many, box bool
	}{
		{"https://*.larderpages.net", "https://larder.example.com", true, true, false},
		{"https://larderpages.net", "https://larder.example.com", true, false, true},
		{"https://*.pages.example.com", "https://larder.example.com", true, true, true},
		{"https://*.a.co.uk", "https://b.co.uk", true, true, false},
		{"https://larder.example.com:8443", "https://larder.example.com", false, false, false},
		{"https://LARDER.example.com.", "https://larder.example.com", false, false, false},
		{"https://*.example.com", "https://larder.example.com", false, false, false},
		{"https://pages.example.com/path", "https://larder.example.com", false, false, false},
		{"pages.example.com", "https://larder.example.com", false, false, false},
		{"javascript:alert(1)", "https://larder.example.com", false, false, false},
		{"http://*.localhost:9000", "http://127.0.0.1:9000", true, true, false},
	} {
		h, err := parseHost(c.site, c.panel)
		if (err == nil) != c.ok || c.ok && (h.many != c.many || h.sandbox != c.box) {
			t.Errorf("%s for %s: %+v %v", c.site, c.panel, h, err)
		}
	}
}

func get(h http.Handler, host, target string, head ...string) *http.Response {
	r := httptest.NewRequest("GET", target, nil)
	r.Host = host
	r.Header.Set("User-Agent", "Mozilla/5.0")
	for i := 0; i+1 < len(head); i += 2 {
		r.Header.Set(head[i], head[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Result()
}

func body(r *http.Response) string { b, _ := io.ReadAll(r.Body); return string(b) }

func (s *service) out(t *testing.T, c *ctx, folder, slug, access string, plain bool) int64 {
	t.Helper()
	var id int64
	if err := s.do(c.WSID(), func(x tx) error {
		f, err := find(x, space{c.WSID(), c.UID()}, folder)
		if err != nil {
			return err
		}
		if id, err = s.newSite(x, c, f.I("id"), "", slug); err != nil {
			return err
		}
		if _, err = x.Exec("UPDATE sites SET access=? WHERE id=?", access, id); err != nil {
			return err
		}
		r, _ := x.One("SELECT * FROM sites WHERE id=?", id)
		_, _, err = s.publish(x, r, c.UID(), plain, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestSitesAreServedApart(t *testing.T) {
	s, c, h := boot(t, "https://*.pages.test")
	s.must(t, c, "web/index.html", `<script src="a.js"></script><form><input></form>`)
	s.must(t, c, "web/a.js", "alert(1)")
	s.must(t, c, "web/pic.svg", `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	s.must(t, c, "web/.env", "SECRET=1")
	s.must(t, c, "web/sub/index.md", "# Sub")
	s.must(t, c, "web/data.bin", "x")
	id := s.out(t, c, "web", "ann-site", "public", false)
	for p, want := range map[string]string{"/": "text/html; charset=utf-8", "/a.js": "text/javascript; charset=utf-8", "/pic.svg": "image/svg+xml", "/data.bin": "application/octet-stream", "/sub/": "text/html; charset=utf-8"} {
		r := get(h, "ann-site.pages.test", p)
		if r.StatusCode != 200 || r.Header.Get("Content-Type") != want || r.Header.Get("X-Content-Type-Options") != "nosniff" || r.Header.Get("Set-Cookie") != "" || r.Header.Get("Content-Security-Policy") == "" || r.Header.Get(calmKey) != "" {
			t.Error(p, r.StatusCode, r.Header)
		}
	}
	if r := get(h, "ann-site.pages.test", "/sub"); r.StatusCode != 302 || r.Header.Get("Location") != "/sub/" {
		t.Error(r.StatusCode, r.Header)
	}
	for _, p := range []string{"/.env", "/%2e%2e/%2e%2e/app.db", "/..%2f..%2fapp.db", "/sub/..%5c..%5capp.db", "/sub//index.md", "/A.js", "/app", "/login", "/static/app.js", "/api/v1/files", "/nothing"} {
		if r := get(h, "ann-site.pages.test", p); r.StatusCode != 404 {
			t.Error(p, r.StatusCode)
		}
	}
	// the site host shows no panel and the panel shows no live page
	for _, host := range []string{"pages.test", "other.pages.test", "a.ann-site.pages.test"} {
		for _, p := range []string{"/", "/login", "/app", "/healthz"} {
			if r := get(h, host, p); r.StatusCode != 404 {
				t.Error(host, p, r.StatusCode)
			}
		}
	}
	if r := get(h, "panel.test", "/p/ann-site/"); r.StatusCode != 302 || r.Header.Get("Location") != "https://ann-site.pages.test/" {
		t.Error("panel", r.StatusCode, r.Header)
	}
	if r := get(h, "ann-site.pages.test", "/a.js", "Service-Worker", "script"); r.StatusCode != 404 {
		t.Error("service worker", r.StatusCode)
	}
	r := httptest.NewRequest("POST", "/", strings.NewReader("a=1"))
	r.Host = "ann-site.pages.test"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 405 {
		t.Error("post", w.Code)
	}
	// views are counted per page and day, robots and other files are not
	get(h, "ann-site.pages.test", "/", "User-Agent", "Googlebot")
	if n := s.a.DB.Int("SELECT SUM(n) FROM visits WHERE site_id=? AND path='index.html'", id); n != 1 {
		t.Error("views", n)
	}
	// a site stops when it is paused, taken down, or its owner leaves
	for q, undo := range map[string]string{"UPDATE sites SET state='paused'": "UPDATE sites SET state='live'", "UPDATE sites SET state='blocked'": "UPDATE sites SET state='live'", "UPDATE users SET status='suspended'": "UPDATE users SET status='active'", "UPDATE workspaces SET status='suspended'": "UPDATE workspaces SET status='active'", "UPDATE sites SET access='link'": "UPDATE sites SET access='public'", "UPDATE sites SET access='team'": "UPDATE sites SET access='public'"} {
		_, _ = s.a.DB.Exec(q)
		if r := get(h, "ann-site.pages.test", "/"); r.StatusCode != 404 {
			t.Error(q, r.StatusCode)
		}
		_, _ = s.a.DB.Exec(undo)
		if r := get(h, "ann-site.pages.test", "/"); r.StatusCode != 200 {
			t.Error(undo, r.StatusCode)
		}
	}
	// passes end with the membership and with time
	_, _ = s.a.DB.Exec("UPDATE sites SET access='team'")
	_, _ = s.a.DB.Insert("passes", Row{"hash": platform.Hash("t-abc"), "site_id": id, "user_id": c.UID(), "draft": 0, "expires_at": platform.Now() + 60})
	if r := get(h, "t-abc.pages.test", "/"); r.StatusCode != 200 || r.Header.Get("X-Robots-Tag") == "" || r.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("pass", r.StatusCode, r.Header)
	}
	_, _ = s.a.DB.Exec("DELETE FROM members")
	if r := get(h, "t-abc.pages.test", "/"); r.StatusCode != 404 {
		t.Error("pass of a former member", r.StatusCode)
	}
}

func TestOneHostPutsPagesInASandbox(t *testing.T) {
	s, c, h := boot(t, "https://pages.test")
	s.must(t, c, "web/index.html", `<script>1</script>`)
	s.must(t, c, "web/sub/index.html", `x`)
	s.out(t, c, "web", "ann-site", "public", false)
	r := get(h, "pages.test", "/ann-site/")
	if csp := r.Header.Get("Content-Security-Policy"); r.StatusCode != 200 || !strings.Contains(csp, "sandbox") || strings.Contains(csp, "allow-same-origin") {
		t.Error(r.StatusCode, csp)
	}
	if r := get(h, "pages.test", "/ann-site/sub"); r.Header.Get("Location") != "/ann-site/sub/" {
		t.Error(r.Header)
	}
	for _, p := range []string{"//evil.example", "/%5cevil.example", "//evil.example/%2e%2e"} {
		if l := get(h, "pages.test", p).Header.Get("Location"); strings.HasPrefix(l, "//") || strings.Contains(l, "\\") {
			t.Error(p, l)
		}
	}
}

func TestPlainPagesWithoutAHost(t *testing.T) {
	s, c, h := boot(t, "")
	s.must(t, c, "web/index.html", `<h1 onclick="x()">Hi</h1><script>alert(1)</script><img src="p.png"><a href="b.html">b</a>`)
	s.must(t, c, "web/b.html", "<style>x</style>two")
	s.must(t, c, "web/p.png", "\x89PNG\r\n\x1a\n0000")
	s.must(t, c, "web/fake.png", "<html><script>alert(1)</script>")
	s.must(t, c, "web/x.svg", "<svg><script>alert(1)</script></svg>")
	s.must(t, c, "web/x.js", "alert(1)")
	err := s.do(c.WSID(), func(x tx) error {
		f, _ := find(x, space{c.WSID(), c.UID()}, "web")
		id, err := s.newSite(x, c, f.I("id"), "", "ann-site")
		if err != nil {
			return err
		}
		r, _ := x.One("SELECT * FROM sites WHERE id=?", id)
		_, _, err = s.publish(x, r, c.UID(), false, "")
		return err
	})
	if !isUser(err) || !strings.Contains(err.Error(), "SITE_URL") {
		t.Fatal("active content must be refused:", err)
	}
	s.out(t, c, "web", "ann-site", "public", true)
	r := get(h, "panel.test", "/p/ann-site/")
	b := body(r)
	if r.StatusCode != 200 || live1.MatchString(strings.SplitN(b, "<main>", 2)[1]) || !strings.Contains(b, `src="/p/ann-site/p.png"`) || !strings.Contains(r.Header.Get("Content-Security-Policy"), "default-src 'none'") || !strings.Contains(r.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Error(r.StatusCode, r.Header, b)
	}
	for p, want := range map[string]string{"p.png": "200 image/png", "fake.png": "200 application/octet-stream", "x.svg": "404", "x.js": "404", "b": "200 text/html; charset=utf-8"} {
		r := get(h, "panel.test", "/p/ann-site/"+p)
		if got := fmt.Sprintf("%d %s", r.StatusCode, r.Header.Get("Content-Type")); !strings.HasPrefix(got, want) {
			t.Error(p, got)
		}
		if want == "200 application/octet-stream" && !strings.HasPrefix(r.Header.Get("Content-Disposition"), "attachment") {
			t.Error(p, "is not a download")
		}
	}
	// a release with live pages stays closed when the host goes away
	_, _ = s.a.DB.Exec("UPDATE releases SET plain=0")
	if r := get(h, "panel.test", "/p/ann-site/"); r.StatusCode != 503 {
		t.Error(r.StatusCode)
	}
}

func TestActiveWeb(t *testing.T) {
	for page, live := range map[string]bool{"<h1>x</h1><p>a <a href=b>b</a>": false, "<head><title>x</title><meta charset=utf-8></head>": false, "<script>": true, "<p onclick=x>": true, "<p style=x>": true, "<link rel=stylesheet href=x>": true, "<a href=' javascript:x'>": true, "<form>": true, "<meta http-equiv=refresh>": true, "<!-- <script> -->": false} {
		if got := activeWeb(page) != ""; got != live {
			t.Error(page, got)
		}
	}
}

func TestRoomIsNotOverrun(t *testing.T) {
	s, c, _ := boot(t, "")
	mb := strings.Repeat("x", 30<<20)
	var wg sync.WaitGroup
	var mu sync.Mutex
	good := 0
	for i := range 12 {
		wg.Go(func() {
			_, err := s.save(space{c.WSID(), c.UID()}, c.UID(), fmt.Sprintf("f%d.bin", i), []byte(mb), -1, "")
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				good++
			} else if !isUser(err) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if used, _ := s.used(c.WSID()); good != 6 || used != 180<<20 {
		t.Error("files", good, "bytes", used)
	}
	if n := blobsOnDisk(t, s); n != 6 {
		t.Error("contents on disk", n)
	}
}

func TestVersionsTrashAndContents(t *testing.T) {
	s, c, _ := boot(t, "")
	for i := range 25 {
		s.must(t, c, "a.txt", fmt.Sprint("text ", i))
	}
	n := s.must(t, c, "a.txt", "last")
	if k := s.a.DB.Int("SELECT COUNT(*) FROM versions"); k != keepOld || blobsOnDisk(t, s) != keepOld {
		t.Error("versions", k, blobsOnDisk(t, s))
	}
	if _, err := s.save(space{c.WSID(), c.UID()}, c.UID(), "a.txt", []byte("late"), 3, ""); err != errOld || s.text(t, c, "a.txt") != "last" {
		t.Error("an old version must not win", err)
	}
	if err := s.do(c.WSID(), func(x tx) error { return x.trash(n) }); err != nil {
		t.Fatal(err)
	}
	s.must(t, c, "a.txt", "other")
	if err := s.do(c.WSID(), func(x tx) error {
		r, _ := x.One("SELECT * FROM nodes WHERE id=?", n.I("id"))
		name, err := x.restore(r)
		if name != "a (restored 1).txt" {
			t.Error(name)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.do(c.WSID(), func(x tx) error { return x.forget("workspace_id=?", c.WSID()) }); err != nil || blobsOnDisk(t, s) != 0 {
		t.Error(err, blobsOnDisk(t, s))
	}
}

func TestNames(t *testing.T) {
	for _, n := range []string{"", ".", "..", "a/b", `a\b`, "a\x00b", "a\nb", "a\u202eb", strings.Repeat("x", 121), "\xff"} {
		if _, err := cleanName(n); err == nil {
			t.Errorf("%q must be refused", n)
		}
	}
	if ns, err := split("/a//b/ c /"); err != nil || strings.Join(ns, "|") != "a|b|c" {
		t.Error(ns, err)
	}
	if _, err := split("a/../b"); err == nil {
		t.Error("dots")
	}
}

func TestMoves(t *testing.T) {
	s, c, _ := boot(t, "")
	s.must(t, c, "a/b/c.txt", "1")
	try := func(from string, to space, parent, name string) error {
		return s.do(c.WSID(), func(x tx) error {
			n, _ := find(x, space{c.WSID(), c.UID()}, from)
			p, _ := find(x, to, parent)
			return x.move(n, to, p.I("id"), name)
		})
	}
	me := space{c.WSID(), c.UID()}
	if try("a", me, "a/b", "a") == nil {
		t.Error("a folder went into itself")
	}
	if try("a", me, "", "Team") == nil {
		t.Error("the name of the shared shelf was taken")
	}
	if err := try("a", space{c.WSID(), 0}, "", "shared"); err != nil || s.text(t, c, "Team/shared/b/c.txt") != "1" {
		t.Error(err)
	}
	if s.a.DB.Int("SELECT COUNT(*) FROM nodes WHERE user_id<>0") != 0 {
		t.Error("something stayed private")
	}
}

func archive(fs ...func(*zip.Writer)) string {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, f := range fs {
		f(z)
	}
	_ = z.Close()
	return b.String()
}

func file(name, text string, mode os.FileMode) func(*zip.Writer) {
	return func(z *zip.Writer) {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(mode)
		w, _ := z.CreateHeader(h)
		_, _ = io.WriteString(w, text)
	}
}

func TestArchives(t *testing.T) {
	s, c, _ := boot(t, "")
	many := []func(*zip.Writer){}
	for i := range maxTree + 1 {
		many = append(many, file(fmt.Sprint(i), "", 0o600))
	}
	zero := strings.Repeat("\x00", 40<<20)
	before := 0
	for name, z := range map[string]string{
		"dots": archive(file("../x", "1", 0o600)), "root": archive(file("/etc/x", "1", 0o600)), "back": archive(file(`a\..\x`, "1", 0o600)), "link": archive(file("l", "/etc/passwd", os.ModeSymlink|0o777)), "pipe": archive(file("p", "", os.ModeNamedPipe|0o600)), "drive": archive(file("C:/x", "1", 0o600)),
		"many": archive(many...), "bomb": archive(file("a", zero, 0o600)), "full": archive(file("a", zero[:1<<19], 0o600), file("b", zero, 0o600)), "twice": archive(file("a.txt", "1", 0o600), file("A.txt", "2", 0o600)), "clash": archive(file("a", "1", 0o600), file("a/b", "2", 0o600)), "text": "no archive", "empty": archive(), "deep": archive(file(strings.Repeat("a/", 40)+"x", "1", 0o600)),
	} {
		n := s.must(t, c, name+".zip", z)
		before = blobsOnDisk(t, s)
		if _, _, err := s.unpack(c, n); !isUser(err) {
			t.Error(name, err)
		}
		if got := blobsOnDisk(t, s); got != before {
			t.Error(name, "left contents behind:", got-before)
		}
		if n := s.a.DB.Int("SELECT COUNT(*) FROM nodes WHERE dir=1"); n != 0 {
			t.Error(name, "left folders behind")
		}
	}
	n := s.must(t, c, "ok.zip", archive(file("d/", "", os.ModeDir|0o700), file("d/a.txt", "one", 0o600), file("b.txt", "two", 0o600)))
	if _, k, err := s.unpack(c, n); err != nil || k != 2 || s.text(t, c, "ok/d/a.txt") != "one" {
		t.Error(k, err)
	}
}

func TestTemplates(t *testing.T) {
	d := data{now: time.Date(2026, 5, 2, 8, 5, 0, 0, time.UTC), page: `{"rates":{"EUR":1.25,"big":12345678901},"list":[{"n":"x"}],"q":"{{date}}"}`, cols: []col{{ID: 1, Name: "Name"}, {ID: 2, Name: "Note"}}, rows: []line{{Cells: map[string]string{"1": "Ada", "2": "a|b\nc"}}, {Cells: map[string]string{"1": "{{page}}"}}}}
	for in, want := range map[string]string{"{{date}} {{ time }} {{weekday}}": "2026-05-02 08:05 Saturday", "{{page.rates.EUR}} {{page.rates.big}} {{page.list.0.n}}{{page.list.9.n}}{{page.no}}": "1.25 12345678901 x", "{{page.q}}": "{{date}}", "{{#rows}}\n{{number}}. {{name}}\n{{/rows}}end": "1. Ada\n2. {{page}}\nend", "{{count}}": "2"} {
		if got := d.fill(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	if got := d.table(); !strings.Contains(got, `| Ada | a\|b c |`) {
		t.Error(got)
	}
	for in, ok := range map[string]bool{"{{date}} {{#rows}}{{Anything}}{{/rows}}": true, "{{exec}}": false, "{{#if}}x{{/if}}": false, "{{#rows}}": false, "plain { text }": true} {
		if (checkTemplate(in) == nil) != ok {
			t.Error(in)
		}
	}
}

func TestSchedule(t *testing.T) {
	z, _ := time.LoadLocation("Europe/London")
	at := time.Date(2026, 12, 25, 8, 30, 0, 0, z) // a Friday
	for every, want := range map[string]string{"hour": "2026-12-25 09:15", "day": "2026-12-26 08:15", "workday": "2026-12-28 08:15", "week": "2027-01-01 08:15", "month": "2027-01-01 08:15"} {
		if got := next(Row{"every": every, "at": "08:15", "weekday": int64(5)}, at).Format("2006-01-02 15:04"); got != want {
			t.Error(every, got)
		}
	}
	if !next(Row{"every": "hand", "at": "08:15"}, at).IsZero() {
		t.Error("by hand")
	}
	// the hour that does not exist in spring
	if n := next(Row{"every": "day", "at": "01:30"}, time.Date(2026, 3, 29, 0, 0, 0, 0, z)); n.IsZero() || n.Day() != 29 {
		t.Error(n)
	}
}

func TestAskShowsThenDoesThenUndoes(t *testing.T) {
	s, c, _ := boot(t, "")
	for _, p := range []string{"a.pdf", "b.pdf", "c.txt", "Old/d.pdf"} {
		s.must(t, c, p, p)
	}
	tree := func() string {
		rs, _ := s.a.DB.All("SELECT * FROM nodes WHERE trashed_at=0 ORDER BY id")
		out := []string{}
		for _, r := range rs {
			b := ""
			if !r.B("dir") {
				x, _ := s.current(r)
				b = "=" + string(x)
			}
			out = append(out, s.shown(s.a.DB, r)+b)
		}
		rows := s.a.DB.Int("SELECT COUNT(*) FROM sheet_rows")
		return fmt.Sprint(out, s.a.DB.Int("SELECT COUNT(*) FROM sheets"), rows)
	}
	for _, x := range []struct{ say, want string }{
		{"move all pdf files to Papers", "Papers/a.pdf"}, {"rename c.txt to notes", "notes.txt=c.txt"}, {`write "hello" to c.txt`, "c.txt=hello"}, {`add "more" to c.txt`, "c.txt=c.txt\nmore"}, {"copy Old to Team/Shared", "Team/Shared/Old/d.pdf"}, {"delete Old", "c.txt"}, {"move Old to Archive/2026", "Archive/2026/Old/d.pdf"}, {"new folder One/Two", "One/Two"}, {"new table Guests with Name, Coming and Food", " 1 0"}, {"move d.pdf to the top", "d.pdf=Old/d.pdf"}, {"delete all pdf files in Old", "c.txt=c.txt Old]"},
	} {
		before := tree()
		p, _, ok, err := s.command(c, x.say)
		if err != nil || !ok || len(p.Lines) == 0 {
			t.Error(x.say, ok, err)
			continue
		}
		if tree() != before {
			t.Fatal(x.say, "changed something while it was only shown")
		}
		var undo []back
		if err := s.do(c.WSID(), func(q tx) error {
			lines, u, _, err := s.perform(q, c, p.Acts)
			undo = u
			if strings.Join(lines, "\n") != strings.Join(p.Lines, "\n") {
				t.Error(x.say, "did something else than it showed")
			}
			return err
		}); err != nil {
			t.Fatal(x.say, err)
		}
		if after := tree(); after == before || !strings.Contains(after, x.want) {
			t.Error(x.say, after)
		}
		if err := s.do(c.WSID(), func(q tx) error { return s.revert(q, c, undo) }); err != nil {
			t.Error("undo", x.say, err)
		}
		if after := tree(); after != before {
			t.Errorf("undo %s\n%s\n%s", x.say, before, after)
		}
	}
	for _, x := range []string{"move zzz to Papers", "delete all exe files", "move all pdf files", "rename a.pdf to ../x", "move Old to Old", "add to Nothing: a=1", "publish Nothing", "delete ../../etc"} {
		if _, _, ok, err := s.command(c, x); !ok || !isUser(err) {
			t.Error(x, ok, err)
		}
	}
	if _, _, ok, _ := s.command(c, "how are you today"); ok {
		t.Error("free text is not a command")
	}
}

func TestUndoRefusesAfterAChange(t *testing.T) {
	s, c, _ := boot(t, "")
	s.must(t, c, "a.txt", "one")
	s.must(t, c, "z.txt", "z")
	do := func(say string) []back {
		p, _, _, err := s.command(c, say)
		if err != nil {
			t.Fatal(err)
		}
		var undo []back
		if err := s.do(c.WSID(), func(q tx) error { _, undo, _, err = s.perform(q, c, p.Acts); return err }); err != nil {
			t.Fatal(err)
		}
		return undo
	}
	u := do(`write "two" to a.txt`)
	s.must(t, c, "a.txt", "three")
	if err := s.do(c.WSID(), func(q tx) error { return s.revert(q, c, u) }); !isUser(err) || s.text(t, c, "a.txt") != "three" {
		t.Error(err)
	}
	u = do("new folder Box")
	if err := s.do(c.WSID(), func(q tx) error { // an older file goes into the new folder
		n, _ := find(q, space{c.WSID(), c.UID()}, "z.txt")
		b, _ := find(q, space{c.WSID(), c.UID()}, "Box")
		return q.move(n, space{c.WSID(), c.UID()}, b.I("id"), "z.txt")
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.do(c.WSID(), func(q tx) error { return s.revert(q, c, u) }); !isUser(err) || s.text(t, c, "Box/z.txt") != "z" {
		t.Error("a file that somebody else put there went away", err)
	}
}

func TestPeopleDoNotMeet(t *testing.T) {
	s, ann, _ := boot(t, "")
	bob := person(t, s, "bob")
	if err := s.a.AddMember(ann.WSID(), bob.UID(), "viewer"); err != nil {
		t.Fatal(err)
	}
	guest := &ctx{App: s.a, User: bob.User, WS: ann.WS, Role: "viewer", R: bob.R}
	n, shared := s.must(t, ann, "secret plan.txt", "treasure"), s.must(t, ann, "Team/rules.txt", "treasure rules")
	if _, err := s.node(s.a.DB, guest, n.I("id"), false); err != platform.ErrNotFound {
		t.Error(err)
	}
	if _, err := s.node(s.a.DB, guest, shared.I("id"), false); err != nil {
		t.Error(err)
	}
	if _, err := s.node(s.a.DB, guest, shared.I("id"), true); err != platform.ErrForbidden {
		t.Error(err)
	}
	if _, err := s.node(s.a.DB, bob, shared.I("id"), false); err != platform.ErrNotFound {
		t.Error(err)
	}
	if rs, _ := s.lookup(ann.WSID(), bob.UID(), "treasure", 9); len(rs) != 1 || rs[0].S("name") != "rules.txt" {
		t.Error(rs)
	}
	for _, x := range []string{"delete Team/rules.txt", `write "x" to Team/new.txt`, "move Team/rules.txt to Mine", "new folder Team/x"} {
		if _, _, _, err := s.command(guest, x); err != platform.ErrForbidden {
			t.Error(x, err)
		}
	}
	if _, _, _, err := s.command(guest, "delete secret plan.txt"); !isUser(err) {
		t.Error(err)
	}
}

func TestFetchKeepsTheKey(t *testing.T) {
	s, _, _ := boot(t, "")
	seen := ""
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("hi"))
	}))
	defer other.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, 302) }))
	defer first.Close()
	if _, err := s.fetch(context.Background(), first.URL, ""); !isUser(err) || strings.Contains(err.Error(), "127.") {
		t.Error("private addresses must be refused", err)
	}
	s.a.Cfg.AllowPrivateNet = true
	if b, err := s.fetch(context.Background(), first.URL, ""); err != nil || b != "hi" {
		t.Error(b, err)
	}
	if _, err := s.fetch(context.Background(), first.URL, "Bearer k"); !isUser(err) || seen != "" {
		t.Error("the key left its host", err, seen)
	}
}

func TestCells(t *testing.T) {
	for _, x := range []struct {
		k  col
		in string
		ok bool
	}{{col{Kind: "number"}, "1,5", true}, {col{Kind: "number"}, "NaN", false}, {col{Kind: "number"}, "1e99", false}, {col{Kind: "date"}, "2026-02-30", false}, {col{Kind: "email"}, "a@b.test", true}, {col{Kind: "email"}, "A <a@b.test>", false}, {col{Kind: "choice", Choices: []string{"Yes"}}, "yes", true}, {col{Kind: "choice", Choices: []string{"Yes"}}, "no", false}, {col{Required: true}, " ", false}, {col{Kind: "text"}, strings.Repeat("x", 501), false}} {
		if _, err := cell(x.k, x.in); (err == nil) != x.ok {
			t.Error(x.k.Kind, x.in, err)
		}
	}
	if csvCell("=1+1") != "'=1+1" || csvCell("-5") != "-5" {
		t.Error("formulas")
	}
}

func FuzzSplit(f *testing.F) {
	f.Add("a/../b")
	f.Fuzz(func(t *testing.T, p string) {
		ns, err := split(p)
		if err != nil {
			return
		}
		for _, n := range ns {
			if n == "" || n == "." || n == ".." || strings.ContainsAny(n, "/\\\x00") {
				t.Fatalf("%q -> %q", p, ns)
			}
		}
	})
}
