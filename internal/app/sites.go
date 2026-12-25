package app

import (
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"

	"github.com/imranbru99/zo-computer-alternative-source-code/internal/platform"
)

const (
	keepReleases = 10
	passHours    = 12
)

var (
	slugRe   = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	reserved = []string{"www", "mail", "admin", "app", "api", "static", "login", "panel", "smtp", "imap", "ftp", "ns1", "ns2", "autodiscover", "autoconfig", "mta-sts", "localhost", "support", "billing", "account", "accounts", "secure"}
	// files that only make sense on a page that may run scripts and styles
	activeExt = []string{"js", "mjs", "css", "svg", "wasm", "xml", "webmanifest"}
)

func checkSlug(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if len(v) < 3 || len(v) > 40 || !slugRe.MatchString(v) || slices.Contains(reserved, v) || len(v) > 1 && (strings.HasPrefix(v, "k-") || strings.HasPrefix(v, "d-") || strings.HasPrefix(v, "t-") || strings.HasPrefix(v, "xn-")) {
		return "", fail("The address needs 3 to 40 small letters, digits and hyphens. A few names, such as admin and www, are reserved.")
	}
	return v, nil
}

// siteOf returns a site that the person may manage. Sites from the team shelf belong to all editors.
func (s *service) siteOf(q querier, c *ctx, id int64, write bool) (Row, error) {
	x, err := q.One("SELECT * FROM sites WHERE id=? AND workspace_id=? AND user_id IN(0,?)", id, c.WSID(), c.UID())
	if err != nil {
		return nil, err
	}
	if x == nil {
		return nil, platform.ErrNotFound
	}
	if write && !c.Can("editor") {
		return nil, platform.ErrForbidden
	}
	return x, nil
}

// label is the part of the address that names a site for its current kind of access.
func label(x Row) string {
	if x.S("access") == "public" {
		return x.S("slug")
	}
	return "k-" + x.S("key")
}

// addressOf returns where visitors find a site. Team sites have no address of their own.
func (s *service) addressOf(x Row) string {
	switch {
	case x.S("access") == "team":
		return s.a.Cfg.BaseURL + "/app/sites/" + x.S("id") + "/visit"
	case s.site.set():
		return s.site.address(label(x))
	}
	return s.a.Cfg.BaseURL + "/p/" + label(x) + "/"
}

// goodSite is true for a site that visitors may see: released, not paused or blocked, and its owner is still here.
const goodSite = ` s.state='live' AND s.release_id>0 AND EXISTS(SELECT 1 FROM workspaces w WHERE w.id=s.workspace_id AND w.status='active') AND (s.user_id=0 OR EXISTS(SELECT 1 FROM members m JOIN users u ON u.id=m.user_id AND u.status='active' WHERE m.workspace_id=s.workspace_id AND m.user_id=s.user_id))`

// part is one file of a release or a draft.
type part struct {
	path, blob string
	size       int64
}

// parts lists what a folder would publish and what stays out.
func (s *service) parts(q querier, folder int64) (in []part, out []string, err error) {
	all, err := under(q, folder, maxTree*2)
	if err != nil {
		return nil, nil, err
	}
	for _, x := range all {
		p := x.S("path")
		if x.B("dir") {
			continue
		}
		if strings.HasPrefix(p, ".") || strings.Contains(p, "/.") {
			out = append(out, p)
			continue
		}
		in = append(in, part{p, x.S("blob"), x.I("size")})
	}
	if len(in) > maxTree {
		return nil, nil, fail("A site can have 2,000 files.")
	}
	return in, out, nil
}

// active explains which parts of a folder need scripts, styles or other live content.
func (s *service) active(in []part) []string {
	out := []string{}
	for _, p := range in {
		e, why := ext(p.path), ""
		switch {
		case slices.Contains(activeExt, e):
			why = "is a " + strings.ToUpper(e) + " file"
		case e == "html" || e == "htm":
			b, err := s.read(p.blob, maxFile)
			if err != nil {
				why = "could not be read"
			} else {
				why = activeWeb(string(b))
			}
		}
		if why != "" {
			out = append(out, p.path+" "+why)
		}
	}
	return out
}

// activeWeb names the first live element of a page, or nothing for a plain page.
func activeWeb(page string) string {
	z := html.NewTokenizer(strings.NewReader(page))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return ""
		case html.StartTagToken, html.SelfClosingTagToken:
			t := z.Token()
			if t.Data != "head" && t.Data != "title" && (silent[t.DataAtom] || slices.Contains([]string{"form", "link", "base", "frame", "portal", "dialog"}, t.Data)) {
				return "uses <" + t.Data + ">"
			}
			if t.Data == "meta" {
				for _, a := range t.Attr {
					if a.Key == "http-equiv" && !strings.EqualFold(a.Val, "content-type") {
						return "uses <meta http-equiv>"
					}
				}
			}
			for _, a := range t.Attr {
				if strings.HasPrefix(a.Key, "on") || a.Key == "style" || a.Key == "srcdoc" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(a.Val)), "javascript:") {
					return "uses the attribute " + a.Key
				}
			}
		}
	}
}

// publish makes a release from the folder of a site. It returns the release before it.
func (s *service) publish(t tx, x Row, by int64, plain bool, note string) (n, before int64, err error) {
	f, err := t.One("SELECT * FROM nodes WHERE id=? AND workspace_id=? AND user_id=? AND dir=1"+live, x.I("folder_id"), x.I("workspace_id"), x.I("user_id"))
	if err != nil {
		return 0, 0, err
	}
	if f == nil {
		return 0, 0, fail("The folder of this site is in the trash. Bring it back first.")
	}
	if x.S("state") == "blocked" {
		return 0, 0, fail("An administrator took this site down: %s", x.S("blocked"))
	}
	in, _, err := s.parts(t, f.I("id"))
	if err != nil {
		return 0, 0, err
	}
	if !slices.ContainsFunc(in, func(p part) bool {
		return slices.Contains([]string{"index.html", "index.htm", "index.md"}, strings.ToLower(p.path))
	}) {
		return 0, 0, fail("The folder needs a first page. Add a file named index.html or index.md.")
	}
	if !s.site.set() {
		if a := s.active(in); len(a) > 0 && !plain {
			return 0, 0, fail("This server has no separate address for sites, so pages with scripts or styles cannot be published: %s. Publish as plain pages, or ask the operator to set SITE_URL.", strings.Join(a[:min(3, len(a))], ", "))
		}
		plain = true
	}
	total := int64(0)
	for _, p := range in {
		total += p.size
	}
	n = t.Int("SELECT COALESCE(MAX(n),0)+1 FROM releases WHERE site_id=?", x.I("id"))
	id, err := t.Insert("releases", Row{"site_id": x.I("id"), "n": n, "plain": plain, "files": len(in), "size": total, "note": platform.Trunc(200, note), "by_user": by, "created_at": platform.Now()})
	if err != nil {
		return 0, 0, err
	}
	for _, p := range in {
		if _, err := t.Exec("INSERT INTO site_files(release_id,path,blob,size) VALUES(?,?,?,?)", id, p.path, p.blob, p.size); err != nil {
			return 0, 0, err
		}
	}
	state := x.S("state")
	if state == "draft" {
		state = "live"
	}
	if _, err = t.Exec("UPDATE sites SET release_id=?,state=?,updated_at=? WHERE id=?", id, state, platform.Now(), x.I("id")); err != nil {
		return 0, 0, err
	}
	_, err = t.Exec("DELETE FROM releases WHERE site_id=? AND n<=? AND id<>?", x.I("id"), n-keepReleases, id)
	return n, x.I("release_id"), err
}

func (s *service) newSite(t tx, c *ctx, folder int64, title, slug string) (int64, error) {
	f, err := s.node(t, c, folder, true)
	if err != nil {
		return 0, err
	}
	if !f.B("dir") {
		return 0, fail("Choose a folder.")
	}
	if title == "" {
		title = f.S("name")
	}
	if slug, err = checkSlug(slug); err != nil {
		return 0, err
	}
	if t.Int("SELECT COUNT(*) FROM sites WHERE slug=?", slug) > 0 {
		return 0, fail("The address %s is taken. Choose another one.", slug)
	}
	if t.Int("SELECT COUNT(*) FROM sites WHERE folder_id=?", folder) > 0 {
		return 0, fail("This folder already has a site.")
	}
	w, _ := t.One("SELECT * FROM workspaces WHERE id=?", c.WSID())
	if lim := s.a.PlanOf(w).Limits["sites"]; lim >= 0 && t.Int("SELECT COUNT(*) FROM sites WHERE workspace_id=?", c.WSID()) >= lim {
		return 0, fail("Your plan includes %d sites. Upgrade or delete one.", lim)
	}
	now := platform.Now()
	return t.Insert("sites", Row{"workspace_id": c.WSID(), "user_id": f.I("user_id"), "folder_id": folder, "title": platform.Trunc(100, title), "slug": slug, "key": platform.Token(16), "created_by": c.UID(), "created_at": now, "updated_at": now})
}

func suggestSlug(name string, id int64) string {
	v := platform.Slug(name)
	if len(v) > 32 {
		v = strings.Trim(v[:32], "-")
	}
	if _, err := checkSlug(v); err != nil {
		v = "site-" + strconv.FormatInt(id, 10)
	}
	return v
}

func (s *service) siteRoutes() {
	a, db := s.a, s.a.DB
	week := func() string { return time.Now().UTC().AddDate(0, 0, -6).Format(time.DateOnly) }
	a.Member("GET /app/sites", "viewer", func(c *ctx) error {
		rs, err := db.All("SELECT s.*,(SELECT COALESCE(SUM(n),0) FROM visits v WHERE v.site_id=s.id AND v.day>=?) AS seen,(SELECT created_at FROM releases r WHERE r.id=s.release_id) AS out_at FROM sites s WHERE workspace_id=? AND user_id IN(0,?) ORDER BY title", week(), c.WSID(), c.UID())
		if err != nil {
			return err
		}
		for _, x := range rs {
			x["Address"] = s.addressOf(x)
		}
		d := Row{"Title": "Sites", "Rows": rs, "Host": s.site.set(), "Folders": s.siteFolders(c)}
		if c.Can("manager") {
			// managers see what is public, but not what is behind a private address
			o, _ := db.All("SELECT s.id,s.title,s.slug,s.access,s.state,u.name AS who FROM sites s JOIN users u ON u.id=s.user_id WHERE s.workspace_id=? AND s.user_id NOT IN(0,?) AND s.access='public' AND s.state IN('live','paused') AND s.release_id>0 ORDER BY s.title", c.WSID(), c.UID())
			for _, x := range o {
				x["Address"] = s.addressOf(x)
			}
			d["Others"] = o
		}
		return c.Render("sites", d)
	})
	a.Member("POST /app/sites", "editor", func(c *ctx) error {
		var id int64
		err := s.do(c.WSID(), func(t tx) error {
			_, folder, err := s.place(t, c, c.F("folder"), true)
			if err != nil {
				return err
			}
			if folder == 0 {
				return fail("Choose a folder. The whole shelf cannot be a site.")
			}
			slug := c.F("slug")
			if slug == "" {
				f, _ := s.node(t, c, folder, true)
				if slug = suggestSlug(f.S("name"), folder); t.Int("SELECT COUNT(*) FROM sites WHERE slug=?", slug) > 0 {
					slug += "-" + platform.Token(2)
				}
			}
			id, err = s.newSite(t, c, folder, c.F("title"), slug)
			return err
		})
		if err != nil {
			return err
		}
		return c.Go(fmt.Sprintf("/app/sites/%d", id), "Draft created. Nothing is published yet.")
	})
	a.Member("POST /app/sites/{id}/hold", "manager", func(c *ctx) error {
		x, err := db.One("SELECT * FROM sites WHERE id=? AND workspace_id=? AND access='public' AND state='live'", c.ID("id"), c.WSID())
		if err != nil || x == nil {
			return platform.ErrNotFound
		}
		if _, err := db.Run("UPDATE sites SET state='paused' WHERE id=? AND state='live'", x.I("id")); err != nil {
			return err
		}
		c.Audit("site.pause", x.S("title"))
		if x.I("user_id") > 0 {
			a.Notify(x.I("user_id"), "A manager paused your site "+x.S("title"), "/app/sites/"+x.S("id"))
		}
		return c.Go("/app/sites", "The site is paused.")
	})
	a.Member("GET /app/sites/{id}", "viewer", func(c *ctx) error {
		x, err := s.siteOf(db, c, c.ID("id"), false)
		if err != nil {
			return err
		}
		f, _ := db.One("SELECT * FROM nodes WHERE id=?"+live, x.I("folder_id"))
		rel, err := db.All("SELECT r.*,COALESCE(u.name,'') AS who FROM releases r LEFT JOIN users u ON u.id=r.by_user WHERE site_id=? ORDER BY n DESC", x.I("id"))
		if err != nil {
			return err
		}
		for _, r := range rel {
			r["Size"] = size(r.I("size"))
		}
		d := Row{"Title": x.S("title"), "X": x, "Releases": rel, "Address": s.addressOf(x), "Host": s.site.set(), "Edit": c.Can("editor"), "Plain": len(rel) > 0 && rel[0].B("plain")}
		if f != nil {
			d["Folder"], d["FolderPath"] = f, s.shown(db, f)
			in, out, err := s.parts(db, f.I("id"))
			if err != nil {
				d["Problem"] = err.Error()
			}
			d["Out"], d["Count"] = out, len(in)
			if !s.site.set() {
				d["Active"] = s.active(in)
			}
			d["Changes"] = s.changes(in, x.I("release_id"))
		}
		days, _ := db.All("SELECT day,SUM(n) AS n FROM visits WHERE site_id=? AND day>=? GROUP BY day", x.I("id"), time.Now().UTC().AddDate(0, 0, -13).Format(time.DateOnly))
		by := map[string]int64{}
		for _, v := range days {
			by[v.S("day")] = v.I("n")
		}
		pts, sum := []platform.Point{}, int64(0)
		for i := 13; i >= 0; i-- {
			t := time.Now().UTC().AddDate(0, 0, -i)
			pts = append(pts, platform.Point{Label: t.Format("2 Jan"), N: by[t.Format(time.DateOnly)]})
			sum += by[t.Format(time.DateOnly)]
		}
		d["Points"], d["Sum"] = pts, sum
		d["Pages"], _ = db.All("SELECT path,SUM(n) AS n FROM visits WHERE site_id=? AND day>=? GROUP BY path ORDER BY SUM(n) DESC,path LIMIT 8", x.I("id"), time.Now().UTC().AddDate(0, 0, -13).Format(time.DateOnly))
		return c.Render("site", d)
	})
	a.Member("POST /app/sites/{id}/publish", "editor", func(c *ctx) error {
		id := c.ID("id")
		var n int64
		err := s.do(c.WSID(), func(t tx) error {
			x, err := s.siteOf(t, c, id, true)
			if err != nil {
				return err
			}
			n, _, err = s.publish(t, x, c.UID(), c.F("plain") == "1", c.F("note"))
			return err
		})
		if err != nil {
			return err
		}
		c.Audit("site.publish", "Site "+c.R.PathValue("id")+", release "+strconv.FormatInt(n, 10))
		return c.Go(fmt.Sprintf("/app/sites/%d", id), fmt.Sprintf("Release %d is out.", n))
	})
	a.Member("POST /app/sites/{id}/release", "editor", func(c *ctx) error {
		x, err := s.siteOf(db, c, c.ID("id"), true)
		if err != nil {
			return err
		}
		r, _ := db.One("SELECT * FROM releases WHERE id=? AND site_id=?", c.F("release"), x.I("id"))
		if r == nil {
			return platform.ErrNotFound
		}
		if _, err := db.Run("UPDATE sites SET release_id=?,updated_at=? WHERE id=?", r.I("id"), platform.Now(), x.I("id")); err != nil {
			return err
		}
		return c.Go("/app/sites/"+x.S("id"), "Release "+r.S("n")+" is shown again.")
	})
	a.Member("POST /app/sites/{id}/settings", "editor", func(c *ctx) error {
		id := c.ID("id")
		err := s.do(c.WSID(), func(t tx) error {
			x, err := s.siteOf(t, c, id, true)
			if err != nil {
				return err
			}
			slug, err := checkSlug(c.F("slug"))
			if err != nil {
				return err
			}
			if !slices.Contains([]string{"public", "link", "team"}, c.F("access")) || c.F("title") == "" {
				return fail("Give the site a title and choose who can see it.")
			}
			if t.Int("SELECT COUNT(*) FROM sites WHERE slug=? AND id<>?", slug, id) > 0 {
				return fail("The address %s is taken. Choose another one.", slug)
			}
			key := x.S("key")
			if c.F("access") != x.S("access") { // an old private address must not come back to life
				key = platform.Token(16)
			}
			_, err = t.Exec("UPDATE sites SET title=?,slug=?,access=?,key=?,updated_at=? WHERE id=?", platform.Trunc(100, c.F("title")), slug, c.F("access"), key, platform.Now(), id)
			return err
		})
		if err != nil {
			return err
		}
		return c.Go(fmt.Sprintf("/app/sites/%d", id), "Saved.")
	})
	a.Member("POST /app/sites/{id}/do", "editor", func(c *ctx) error {
		x, err := s.siteOf(db, c, c.ID("id"), true)
		if err != nil {
			return err
		}
		id, to, msg := x.I("id"), "/app/sites/"+x.S("id"), ""
		switch c.F("do") {
		case "pause":
			_, err = db.Run("UPDATE sites SET state='paused' WHERE id=? AND state='live'", id)
			msg = "Paused. Visitors see that nothing is here."
		case "resume":
			_, err = db.Run("UPDATE sites SET state='live' WHERE id=? AND state='paused'", id)
			msg = "The site is back."
		case "key":
			_, err = db.Run("UPDATE sites SET key=? WHERE id=?", platform.Token(16), id)
			msg = "The site has a new private address. The old one stopped working."
		case "delete":
			if x.S("state") == "blocked" {
				return fail("An administrator took this site down. Ask support before you delete it.")
			}
			err = s.do(c.WSID(), func(t tx) error {
				_, err := t.Exec("DELETE FROM sites WHERE id=?", id)
				return err
			})
			c.Audit("site.delete", "Site "+x.S("id"))
			to, msg = "/app/sites", "The site is gone. Its folder is still in your files."
		default:
			err = platform.ErrNotFound
		}
		if err != nil {
			return err
		}
		return c.Go(to, msg)
	})
	// The draft and team sites open through a pass: an address that works for some hours, for one person.
	open := func(draft bool) platform.Handler {
		return func(c *ctx) error {
			x, err := db.One("SELECT * FROM sites s WHERE id=? AND workspace_id=? AND (user_id IN(0,?) OR access='team' AND ?=0 AND"+goodSite+")", c.ID("id"), c.WSID(), c.UID(), draft)
			if err != nil {
				return err
			}
			if x == nil || !draft && (x.S("state") != "live" || x.I("release_id") == 0) {
				return platform.ErrNotFound
			}
			if !s.site.set() {
				p := "/view/"
				if draft {
					p = "/draft/"
				}
				return c.Go("/app/sites/"+x.S("id")+p, "")
			}
			tok, kind := platform.Token(16), "t-"
			if draft {
				kind = "d-"
			}
			_, _ = db.Run("DELETE FROM passes WHERE expires_at<?", platform.Now())
			if _, err := db.Insert("passes", Row{"hash": platform.Hash(kind + tok), "site_id": x.I("id"), "user_id": c.UID(), "draft": draft, "expires_at": platform.Now() + passHours*3600}); err != nil {
				return err
			}
			return c.Go(s.site.address(kind+tok), "")
		}
	}
	a.Member("GET /app/sites/{id}/preview", "viewer", open(true))
	a.Member("GET /app/sites/{id}/visit", "viewer", open(false))
	// The same two in plain form, inside the panel, when there is no separate address.
	inside := func(draft bool, part string) platform.Handler {
		return func(c *ctx) error {
			x, err := db.One("SELECT * FROM sites s WHERE id=? AND workspace_id=? AND (user_id IN(0,?) OR access='team' AND ?=0 AND"+goodSite+")", c.ID("id"), c.WSID(), c.UID(), draft)
			if err != nil {
				return err
			}
			if x == nil || s.site.set() {
				return platform.ErrNotFound
			}
			v := view{site: x, base: "/app/sites/" + x.S("id") + part, plain: true, panel: true, count: !draft}
			if draft {
				v.find = s.draftFiles(x)
			} else {
				v.find = s.releaseFiles(x.I("release_id"))
			}
			s.show(c.W, c.R, v, c.R.PathValue("path"))
			return nil
		}
	}
	a.Member("GET /app/sites/{id}/draft/{path...}", "viewer", inside(true, "/draft"))
	a.Member("GET /app/sites/{id}/view/{path...}", "viewer", inside(false, "/view"))
	// Plain pages on the panel, only while there is no separate address.
	a.Mux.HandleFunc("GET /p/{label}/{path...}", func(w http.ResponseWriter, r *http.Request) {
		if !s.calm(w, r) {
			return
		}
		x := s.byLabel(r.PathValue("label"))
		if x == nil {
			s.nothing(w)
			return
		}
		if s.site.set() {
			http.Redirect(w, r, s.site.address(label(x)), http.StatusFound)
			return
		}
		if db.Int("SELECT plain FROM releases WHERE id=?", x.I("release_id")) == 0 {
			s.message(w, 503, "This page is resting", "The site needs an address of its own, and this server has none at the moment.")
			return
		}
		s.show(w, r, view{site: x, base: "/p/" + r.PathValue("label"), plain: true, panel: true, count: true, find: s.releaseFiles(x.I("release_id"))}, r.PathValue("path"))
	})
	// administration
	a.Staff("GET /admin/sites", "support", func(c *ctx) error {
		q := c.F("q")
		known := q
		if i := strings.Index(q, "k-"); i >= 0 && len(q) >= i+34 { // a reported private address
			known = q[i+2 : i+34]
		} else if i := strings.Index(q, "://"); i >= 0 {
			known = strings.FieldsFunc(q[i+3:], func(r rune) bool { return r == '.' || r == '/' || r == ':' })[0]
			if p := "/p/"; strings.Contains(q, p) || !s.site.many && s.site.set() {
				parts := strings.Split(strings.Trim(q[i+3:], "/"), "/")
				if len(parts) > 1 {
					known = parts[1]
				}
				if known == "p" && len(parts) > 2 {
					known = parts[2]
				}
			}
		}
		rs, err := db.All(`SELECT s.id,s.title,s.slug,s.access,s.state,s.blocked,s.key,s.updated_at,w.name AS workspace,COALESCE(u.name,'') AS who,u.email FROM sites s JOIN workspaces w ON w.id=s.workspace_id LEFT JOIN users u ON u.id=s.created_by WHERE s.release_id>0 AND (?1='' OR s.key=?2 OR s.slug=?2 OR s.access='public' AND s.title LIKE '%'||?1||'%' OR w.name LIKE '%'||?1||'%') ORDER BY s.updated_at DESC LIMIT 200`, q, known)
		if err != nil {
			return err
		}
		for _, x := range rs {
			if x.S("access") == "public" {
				x["Address"] = s.addressOf(x)
			} else if x.S("key") != known {
				x["title"] = "Private site"
			}
			delete(x, "key")
		}
		return c.Render("admin_sites", Row{"Title": "Sites", "Rows": rs, "Q": q, "HostName": s.site.address("name"), "HostSet": s.site.set()})
	})
	a.Staff("POST /admin/sites/{id}", "admin", func(c *ctx) error {
		x, err := db.One("SELECT * FROM sites WHERE id=?", c.ID("id"))
		if err != nil || x == nil {
			return platform.ErrNotFound
		}
		why := platform.Trunc(300, c.F("reason"))
		msg := ""
		if c.F("do") == "block" {
			if why == "" {
				return fail("Write the reason. The owner of the site reads it.")
			}
			_, err = db.Run("UPDATE sites SET state='blocked',blocked=? WHERE id=?", why, x.I("id"))
			msg = "taken down: " + why
		} else {
			_, err = db.Run("UPDATE sites SET state='paused',blocked='' WHERE id=? AND state='blocked'", x.I("id"))
			msg = "released. Its owner can switch it on again"
		}
		if err != nil {
			return err
		}
		to := x.I("user_id")
		if to == 0 {
			to = x.I("created_by")
		}
		a.Notify(to, "Your site "+x.S("title")+" was "+msg, "/app/sites/"+x.S("id"))
		_, _ = db.Insert("audit", Row{"workspace_id": x.I("workspace_id"), "user_id": c.UID(), "action": "admin.site", "detail": "Site " + x.S("id") + " " + msg, "ip": c.IP(), "created_at": platform.Now()})
		return c.Go("/admin/sites", "The site was "+msg+".")
	})
}

// siteFolders are folders that can become a site.
func (s *service) siteFolders(c *ctx) []Row {
	rs, _ := s.a.DB.All(`WITH RECURSIVE t(id,path,u) AS (SELECT id,CASE user_id WHEN 0 THEN 'Team/' ELSE '' END||name,user_id FROM nodes WHERE workspace_id=?1 AND user_id IN(0,?2) AND parent_id=0 AND dir=1 AND trashed_at=0 UNION ALL SELECT n.id,t.path||'/'||n.name,t.u FROM nodes n JOIN t ON n.parent_id=t.id WHERE n.dir=1 AND n.trashed_at=0) SELECT id,path FROM t WHERE id NOT IN(SELECT folder_id FROM sites) ORDER BY EXISTS(SELECT 1 FROM nodes k WHERE k.parent_id=t.id AND k.lname LIKE 'index.%' AND k.trashed_at=0) DESC,u DESC,path LIMIT 300`, c.WSID(), c.UID())
	return rs
}

// changes counts what is different between the folder and the current release.
func (s *service) changes(in []part, release int64) Row {
	rs, _ := s.a.DB.All("SELECT path,blob FROM site_files WHERE release_id=?", release)
	old := map[string]string{}
	for _, r := range rs {
		old[r.S("path")] = r.S("blob")
	}
	list := []string{}
	for _, p := range in {
		b, ok := old[p.path]
		if !ok {
			list = append(list, "new: "+p.path)
		} else if b != p.blob {
			list = append(list, "changed: "+p.path)
		}
		delete(old, p.path)
	}
	for p := range old {
		list = append(list, "gone: "+p)
	}
	slices.Sort(list)
	return Row{"N": len(list), "List": list[:min(12, len(list))]}
}

// ---- showing pages ----

// view is one way to look at a site.
type view struct {
	site                Row
	base                string // what stands in front of the paths of the site
	plain, panel, count bool
	find                func(p string) (part, bool)
}

func (s *service) releaseFiles(release int64) func(string) (part, bool) {
	return func(p string) (part, bool) {
		r, _ := s.a.DB.One("SELECT * FROM site_files WHERE release_id=? AND path=?", release, p)
		return part{r.S("path"), r.S("blob"), r.I("size")}, r != nil
	}
}

func (s *service) draftFiles(x Row) func(string) (part, bool) {
	return func(p string) (part, bool) {
		if strings.HasPrefix(p, ".") || strings.Contains(p, "/.") {
			return part{}, false
		}
		n, _ := s.a.DB.One("SELECT * FROM nodes WHERE id=? AND dir=1"+live, x.I("folder_id"))
		if n == nil {
			return part{}, false
		}
		for _, name := range strings.Split(p, "/") {
			// like in a release, small and capital letters count
			if n, _ = s.a.DB.One("SELECT * FROM nodes WHERE parent_id=? AND name=?"+live, n.I("id"), name); n == nil {
				return part{}, false
			}
		}
		if n.B("dir") {
			return part{}, false
		}
		return part{p, s.blobOf(s.a.DB, n), n.I("size")}, true
	}
}

// byLabel finds a site by its public name or its private key. All misses look the same.
func (s *service) byLabel(l string) Row {
	q, v := "s.access='public' AND s.slug=?", l
	if strings.HasPrefix(l, "k-") {
		q, v = "s.access='link' AND s.key=?", l[2:]
	}
	if len(v) > 40 {
		return nil
	}
	x, _ := s.a.DB.One("SELECT s.* FROM sites s WHERE "+q+" AND"+goodSite, v)
	return x
}

// byPass finds a site through a pass and checks that its holder may still see it.
func (s *service) byPass(l string) (Row, bool) {
	db := s.a.DB
	p, _ := db.One("SELECT * FROM passes WHERE hash=? AND expires_at>?", platform.Hash(l), platform.Now())
	if p == nil {
		return nil, false
	}
	x, _ := db.One("SELECT s.* FROM sites s WHERE id=? AND (?=1 OR s.access='team' AND"+goodSite+")", p.I("site_id"), p.I("draft"))
	if x == nil || !s.may(db, x.I("workspace_id"), p.I("user_id"), "viewer") || p.B("draft") && x.I("user_id") != 0 && x.I("user_id") != p.I("user_id") {
		return nil, false
	}
	return x, p.B("draft")
}

// calm limits how fast one address can ask for pages, which also makes guessing pointless.
func (s *service) calm(w http.ResponseWriter, r *http.Request) bool {
	if s.a.Allow("site:"+(&ctx{R: r, App: s.a}).IP(), 1200, time.Minute) {
		return true
	}
	w.Header().Set("Retry-After", "60")
	s.message(w, 429, "Too many requests", "Please wait a minute.")
	return false
}

// front sends requests for the site host to the sites and everything else to the panel.
// The two never meet: the site host knows no panel route, and the panel shows no live page.
func (s *service) front(panel http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l, ok := s.site.match(r)
		if !ok {
			panel.ServeHTTP(w, r)
			return
		}
		defer func() {
			if v := recover(); v != nil && v != http.ErrAbortHandler {
				s.message(w, 500, "Something went wrong", "Please try again.")
			}
		}()
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			s.message(w, 405, "Not possible", "Pages here can only be read.")
			return
		}
		if !s.calm(w, r) {
			return
		}
		// a service worker would keep pages alive after they are taken down
		if r.Header.Get("Service-Worker") != "" || r.Header.Get("Sec-Fetch-Dest") == "serviceworker" {
			s.nothing(w)
			return
		}
		p, base := strings.TrimPrefix(r.URL.Path, "/"), ""
		if !s.site.many {
			var rest bool
			if l, p, rest = strings.Cut(p, "/"); l != "" && !rest {
				http.Redirect(w, r, (&url.URL{Path: "/" + l + "/"}).String(), http.StatusMovedPermanently)
				return
			}
			base = "/" + l
		}
		if l == "robots.txt" || l == "" {
			s.nothing(w)
			return
		}
		if strings.HasPrefix(l, "d-") || strings.HasPrefix(l, "t-") {
			x, draft := s.byPass(l)
			if x == nil {
				s.message(w, 404, "This visit has ended", "Open the site again from Larder.")
				return
			}
			v := view{site: x, base: base, count: !draft, find: s.releaseFiles(x.I("release_id"))}
			v.plain = !draft && s.a.DB.Int("SELECT plain FROM releases WHERE id=?", x.I("release_id")) == 1
			if draft {
				v.find = s.draftFiles(x)
			}
			w.Header().Set("Referrer-Policy", "no-referrer")
			s.show(w, r, v, p)
			return
		}
		x := s.byLabel(l)
		if x == nil {
			s.nothing(w)
			return
		}
		s.show(w, r, view{site: x, base: base, count: true, plain: s.a.DB.Int("SELECT plain FROM releases WHERE id=?", x.I("release_id")) == 1, find: s.releaseFiles(x.I("release_id"))}, p)
	})
}

const (
	calmKey   = "X-Keep-Policy" // internal, removed before the answer leaves
	pageStyle = `body{margin:0;background:#fff;color:#1d1f1a;font:18px/1.65 Charter,"Bitstream Charter",Georgia,"DejaVu Serif",serif}main{max-width:42rem;margin:0 auto;padding:3.5rem 1.4rem 5rem}h1,h2,h3{line-height:1.2;margin:1.6em 0 .5em}h1{font-size:2.3rem;margin-top:0}a{color:#9c2f16}a+a,b+a,strong+a{margin-left:.8em}img{max-width:100%;height:auto}pre{background:#f3f4ec;padding:1rem;overflow:auto}code{font-size:.88em}blockquote{margin:1.4em 0;padding-left:1.1em;border-left:3px solid #c9cfae}table{border-collapse:collapse;width:100%}td,th{border-bottom:1px solid #d9dccb;padding:.5em .7em;text-align:left}hr{border:0;border-top:1px solid #d9dccb;margin:2.5em 0}`
	// Live pages may use their own scripts and styles but cannot load from or send to other servers.
	liveCSP  = "default-src 'self' 'unsafe-inline' data: blob:; script-src 'self' 'unsafe-inline' 'unsafe-eval' blob:; connect-src 'self'; form-action 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; worker-src 'none'"
	plainCSP = "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'; sandbox allow-popups allow-popups-to-escape-sandbox allow-top-navigation-by-user-activation"
	cage     = "; sandbox allow-scripts allow-forms allow-modals allow-popups allow-popups-to-escape-sandbox allow-downloads allow-top-navigation-by-user-activation"
)

func (s *service) wrap(w http.ResponseWriter, code int, title, body string) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	if h.Get(calmKey) == "" { // the panel has set its own policy already
		h.Set("Content-Security-Policy", plainCSP)
	}
	h.Del(calmKey)
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	_, _ = fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>%s</title><style>%s</style></head><body><main>%s</main></body></html>`, html.EscapeString(title), pageStyle, body)
}

func (s *service) message(w http.ResponseWriter, code int, title, text string) {
	w.Header().Set("Cache-Control", "no-store")
	s.wrap(w, code, title, "<h1>"+html.EscapeString(title)+"</h1><p>"+html.EscapeString(text)+"</p>")
}

func (s *service) nothing(w http.ResponseWriter) {
	s.message(w, 404, "Nothing is here", "The address is wrong, or the site was closed.")
}

// show answers one request for a page or file of a site.
func (s *service) show(w http.ResponseWriter, r *http.Request, v view, p string) {
	if strings.ContainsAny(p, "\\\x00") || strings.Contains(r.URL.RawPath, "%2F") || strings.Contains(r.URL.RawPath, "%2f") {
		s.nothing(w)
		return
	}
	for _, x := range strings.Split(p, "/") {
		if x == ".." || x == "." {
			s.nothing(w)
			return
		}
	}
	f, ok := part{}, false
	try := func(names ...string) {
		for _, n := range names {
			if !ok {
				f, ok = v.find(n)
			}
		}
	}
	if p == "" || strings.HasSuffix(p, "/") {
		try(p+"index.html", p+"index.htm", p+"index.md")
	} else {
		try(p, p+".html", p+".md")
		if !ok {
			if try(p+"/index.html", p+"/index.htm", p+"/index.md"); ok {
				http.Redirect(w, r, (&url.URL{Path: v.base + "/" + p + "/"}).String(), http.StatusFound)
				return
			}
		}
	}
	code := 200
	if !ok {
		if try("404.html", "404.md"); !ok {
			s.nothing(w)
			return
		}
		code = 404
	}
	e, h := ext(f.path), w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-cache")
	if h.Get("Referrer-Policy") == "" || v.panel {
		h.Set("Referrer-Policy", "no-referrer")
	}
	if v.site.S("access") != "public" || !v.count {
		h.Set("X-Robots-Tag", "noindex, nofollow")
	}
	if v.panel {
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
	}
	if strings.HasPrefix(v.base, "/app/") {
		// Pictures of a private page need the session, and a sandboxed page would not send it.
		// The page is plain here and nothing on it can run.
		h.Set("Content-Security-Policy", strings.SplitN(plainCSP, "; sandbox", 2)[0])
		h.Set(calmKey, "1")
	}
	web := e == "html" || e == "htm" || e == "md"
	if web && code == 200 && v.count && r.Method == http.MethodGet && !robot(r.UserAgent()) {
		// a page and a day, never a visitor
		_, _ = s.a.DB.Run("INSERT INTO visits(site_id,day,path,n) VALUES(?,?,?,1) ON CONFLICT(site_id,day,path) DO UPDATE SET n=n+1", v.site.I("id"), time.Now().UTC().Format(time.DateOnly), f.path)
	}
	if e == "md" || web && v.plain {
		b, err := s.read(f.blob, 4<<20)
		if err != nil {
			s.nothing(w)
			return
		}
		link, body, title := siteLinks(v.base, f.path), "", ""
		if e == "md" {
			body, title = Markdown(strings.ToValidUTF8(string(b), "�"), link)
		} else {
			body, title = Clean(strings.ToValidUTF8(string(b), "�"), link)
		}
		if title == "" {
			title = v.site.S("title")
		}
		s.wrap(w, code, title, body)
		return
	}
	h.Del(calmKey)
	file, err := s.open(f.blob)
	if err != nil {
		s.nothing(w)
		return
	}
	defer file.Close()
	t := mimeOf(f.path)
	if v.plain {
		head := make([]byte, 512)
		n, _ := file.Read(head)
		_, _ = file.Seek(0, 0)
		h.Set("Content-Security-Policy", plainCSP)
		if pic := picture(f.path, head[:n]); pic != "" {
			t = pic
		} else if e == "txt" {
			t = "text/plain"
		} else if slices.Contains(activeExt, e) {
			s.nothing(w)
			return
		} else {
			t = "application/octet-stream"
		}
	} else {
		csp := liveCSP
		if s.site.sandbox {
			csp += cage
			if v.site.S("access") == "public" && v.count {
				h.Set("Access-Control-Allow-Origin", "*") // pages in a sandbox have no origin, their own scripts and fonts need this
			}
		}
		h.Set("Content-Security-Policy", csp)
	}
	if t == "application/octet-stream" {
		h.Set("Content-Disposition", attachment(path.Base(f.path)))
	}
	if strings.HasPrefix(t, "text/") {
		t += "; charset=utf-8"
	}
	h.Set("Content-Type", t)
	h.Set("ETag", `"`+f.blob+`"`)
	if code != 200 {
		w.WriteHeader(code)
		if r.Method == http.MethodGet {
			b, _ := s.read(f.blob, maxFile)
			_, _ = w.Write(b)
		}
		return
	}
	http.ServeContent(w, r, "", time.Time{}, file)
}

var robotRe = regexp.MustCompile(`(?i)bot|crawl|spider|slurp|preview|monitor|curl|wget|python|headless`)

func robot(agent string) bool { return agent == "" || robotRe.MatchString(agent) }
