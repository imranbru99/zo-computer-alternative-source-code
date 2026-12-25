package app

import (
	"archive/zip"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/imranbru99/zo-computer-alternative-source-code/internal/platform"
)

// node returns a file or folder that the person may see, or may change when write is set.
func (s *service) node(q querier, c *ctx, id int64, write bool) (Row, error) {
	n, err := q.One("SELECT * FROM nodes WHERE id=? AND workspace_id=? AND user_id IN(0,?)"+live, id, c.WSID(), c.UID())
	if err != nil {
		return nil, err
	}
	if n == nil {
		return nil, platform.ErrNotFound
	}
	if write && n.I("user_id") == 0 && !c.Can("editor") {
		return nil, platform.ErrForbidden
	}
	return n, nil
}

func spaceOf(n Row) space { return space{n.I("workspace_id"), n.I("user_id")} }

// place reads a folder from a form: empty or 0 is the own shelf, "team" the shared one, otherwise the id of a folder.
func (s *service) place(q querier, c *ctx, v string, write bool) (space, int64, error) {
	switch v {
	case "", "0":
		return space{c.WSID(), c.UID()}, 0, nil
	case "team":
		if write && !c.Can("editor") {
			return space{}, 0, platform.ErrForbidden
		}
		return space{c.WSID(), 0}, 0, nil
	}
	id, _ := strconv.ParseInt(v, 10, 64)
	n, err := s.node(q, c, id, write)
	if err != nil {
		return space{}, 0, err
	}
	if !n.B("dir") {
		return space{}, 0, platform.ErrNotFound
	}
	return spaceOf(n), id, nil
}

// where cuts a written path into its shelf and names. "Team/…" is the shared shelf.
func where(c *ctx, p string) (space, []string, error) {
	ns, err := split(p)
	if err != nil {
		return space{}, nil, err
	}
	if len(ns) > 0 && strings.EqualFold(ns[0], teamFolder) {
		return space{c.WSID(), 0}, ns[1:], nil
	}
	return space{c.WSID(), c.UID()}, ns, nil
}

func (s *service) shown(q querier, n Row) string { return spaceOf(n).prefix() + pathOf(q, n) }

func dirLink(sp space, id int64) string {
	switch {
	case id > 0:
		return "/app/files/" + strconv.FormatInt(id, 10)
	case sp.user == 0:
		return "/app/files/team"
	}
	return "/app/files"
}

// crumbs lists the folders above a node, from the top.
func crumbs(q querier, sp space, id int64) []Row {
	out := []Row{}
	for i := 0; id > 0 && i < maxDepth*2; i++ {
		n, _ := q.One("SELECT id,name,parent_id FROM nodes WHERE id=?", id)
		if n == nil {
			break
		}
		out = append([]Row{{"Name": n.S("name"), "Href": dirLink(sp, n.I("id"))}}, out...)
		id = n.I("parent_id")
	}
	if sp.user == 0 {
		out = append([]Row{{"Name": teamFolder, "Href": "/app/files/team"}}, out...)
	}
	return append([]Row{{"Name": "My files", "Href": "/app/files"}}, out...)
}

func (s *service) folders(c *ctx) []string {
	rs, _ := s.a.DB.All(`WITH RECURSIVE t(id,path,u) AS (SELECT id,CASE user_id WHEN 0 THEN 'Team/' ELSE '' END||name,user_id FROM nodes WHERE workspace_id=?1 AND user_id IN(0,?2) AND parent_id=0 AND dir=1 AND trashed_at=0 UNION ALL SELECT n.id,t.path||'/'||n.name,t.u FROM nodes n JOIN t ON n.parent_id=t.id WHERE n.dir=1 AND n.trashed_at=0) SELECT path FROM t ORDER BY u DESC,path LIMIT 500`, c.WSID(), c.UID())
	out := []string{}
	if c.Can("editor") {
		out = append(out, teamFolder)
	}
	for _, r := range rs {
		out = append(out, r.S("path"))
	}
	return out
}

func (s *service) list(c *ctx, sp space, dir int64) error {
	order := map[string]string{"new": "updated_at DESC", "big": "size DESC", "": "lname"}[c.F("sort")]
	if order == "" {
		order = "lname"
	}
	const per = 200
	pg, _ := strconv.Atoi(c.F("page"))
	pg = min(max(pg, 1), 10000)
	rs, err := s.a.DB.All("SELECT n.*,(SELECT COUNT(*) FROM nodes k WHERE k.parent_id=n.id AND k.trashed_at=0) AS kids,(SELECT id FROM sites WHERE folder_id=n.id LIMIT 1) AS site FROM nodes n WHERE workspace_id=? AND user_id=? AND parent_id=?"+live+" ORDER BY dir DESC,"+order+" LIMIT ? OFFSET ?", sp.ws, sp.user, dir, per+1, (pg-1)*per)
	if err != nil {
		return err
	}
	more := len(rs) > per
	if more {
		rs = rs[:per]
	}
	for _, r := range rs {
		r["Kind"], r["Size"], r["Ext"] = kind(r.S("name")), size(r.I("size")), strings.ToUpper(ext(r.S("name")))
	}
	cr := crumbs(s.a.DB, sp, dir)
	at := "0"
	if dir > 0 {
		at = strconv.FormatInt(dir, 10)
	} else if sp.user == 0 {
		at = "team"
	}
	site, _ := s.a.DB.One("SELECT id,title FROM sites WHERE folder_id=? AND ?>0 LIMIT 1", dir, dir)
	team := s.a.DB.Int("SELECT COUNT(*) FROM nodes WHERE workspace_id=? AND user_id=0 AND parent_id=0"+live, sp.ws)
	return c.Render("files", Row{"Title": "Files", "Rows": rs, "Crumbs": cr, "Dir": at, "DirID": dir, "Write": sp.user > 0 || c.Can("editor"), "Top": sp.user > 0 && dir == 0, "TeamCount": team, "Sort": c.F("sort"), "Folders": s.folders(c), "Site": site, "Page": pg, "More": more, "Chunk": chunk, "Max": maxFile, "MaxText": size(maxFile), "Self": dirLink(sp, dir)})
}

func (s *service) fileRoutes() {
	a := s.a
	db := a.DB
	a.Member("GET /app/files", "viewer", func(c *ctx) error {
		if q := c.F("q"); q != "" {
			return s.search(c, q)
		}
		return s.list(c, space{c.WSID(), c.UID()}, 0)
	})
	a.Member("GET /app/files/team", "viewer", func(c *ctx) error { return s.list(c, space{c.WSID(), 0}, 0) })
	a.Member("GET /app/files/{id}", "viewer", func(c *ctx) error {
		n, err := s.node(db, c, c.ID("id"), false)
		if err != nil {
			return err
		}
		if n.B("dir") {
			return s.list(c, spaceOf(n), n.I("id"))
		}
		return s.view(c, n)
	})
	a.Member("GET /app/files/{id}/raw", "viewer", func(c *ctx) error {
		n, err := s.node(db, c, c.ID("id"), false)
		if err != nil {
			return err
		}
		if n.B("dir") {
			return platform.ErrNotFound
		}
		ver := n.I("ver")
		if c.F("v") != "" {
			ver = Row{"v": c.F("v")}.I("v")
		}
		v, err := db.One("SELECT * FROM versions WHERE node_id=? AND ver=?", n.I("id"), ver)
		if err != nil {
			return err
		}
		if v == nil {
			return platform.ErrNotFound
		}
		return s.raw(c.W, c.R, n.S("name"), v.S("blob"), v.I("created_at"), c.F("show") == "1")
	})
	a.Member("GET /app/files/{id}/zip", "viewer", func(c *ctx) error {
		n, err := s.node(db, c, c.ID("id"), false)
		if err != nil {
			return err
		}
		return s.pack(c, n)
	})
	a.Member("POST /app/files/folder", "viewer", func(c *ctx) error {
		var r Row
		err := s.do(c.WSID(), func(t tx) error {
			sp, dir, err := s.place(t, c, c.F("dir"), true)
			if err != nil {
				return err
			}
			name, err := cleanName(c.F("name"))
			if err != nil {
				return err
			}
			if o, err := child(t, sp, dir, name); err != nil {
				return err
			} else if o != nil {
				return fail("%s is already there.", name)
			}
			r, err = t.mkdir(sp, c.UID(), dir, name)
			return err
		})
		if err != nil {
			return err
		}
		return c.Go("/app/files/"+r.S("id"), "Folder created.")
	})
	// writing text
	a.Member("GET /app/write", "viewer", func(c *ctx) error {
		sp, dir, err := s.place(db, c, c.F("dir"), true)
		if err != nil {
			return err
		}
		return c.Render("write", Row{"Title": "New text file", "Dir": c.F("dir"), "Name": platform.Trunc(maxNameSize, c.F("name")), "Text": "", "Ver": 0, "Crumbs": crumbs(db, sp, dir), "Back": dirLink(sp, dir)})
	})
	a.Member("POST /app/write", "viewer", func(c *ctx) error {
		sp, dir, err := s.place(db, c, c.F("dir"), true)
		if err != nil {
			return err
		}
		name := c.F("name")
		if name != "" && path.Ext(name) == "" {
			name += ".md"
		}
		n, err := s.write(c, sp, dir, name, c.R.FormValue("text"), 0)
		if err == errOld || isUser(err) {
			msg := err.Error()
			if err == errOld {
				msg = "A file with this name is already there. Choose another name."
			}
			return c.Render("write", Row{"Title": "New text file", "Dir": c.F("dir"), "Name": c.F("name"), "Text": c.R.FormValue("text"), "Ver": 0, "Crumbs": crumbs(db, sp, dir), "Back": dirLink(sp, dir), "Problem": msg})
		}
		if err != nil {
			return err
		}
		return c.Go("/app/files/"+n.S("id"), "Saved.")
	})
	a.Member("GET /app/files/{id}/edit", "viewer", func(c *ctx) error {
		n, err := s.node(db, c, c.ID("id"), true)
		if err != nil {
			return err
		}
		if !n.B("text") {
			return fail("Only text files of up to %s can be edited here.", size(maxText))
		}
		b, err := s.current(n)
		if err != nil {
			return err
		}
		return c.Render("write", Row{"Title": n.S("name"), "ID": n.I("id"), "Name": n.S("name"), "Text": string(b), "Ver": n.I("ver"), "Crumbs": crumbs(db, spaceOf(n), n.I("parent_id")), "Back": "/app/files/" + n.S("id")})
	})
	a.Member("POST /app/files/{id}/edit", "viewer", func(c *ctx) error {
		n, err := s.node(db, c, c.ID("id"), true)
		if err != nil {
			return err
		}
		if !n.B("text") {
			return platform.ErrNotFound
		}
		_, err = s.write(c, spaceOf(n), n.I("parent_id"), n.S("name"), c.R.FormValue("text"), Row{"v": c.F("ver")}.I("v"))
		if err == errOld || isUser(err) {
			ver := c.F("ver")
			if err == errOld {
				ver = n.S("ver")
			}
			return c.Render("write", Row{"Title": n.S("name"), "ID": n.I("id"), "Name": n.S("name"), "Text": c.R.FormValue("text"), "Ver": ver, "Crumbs": crumbs(db, spaceOf(n), n.I("parent_id")), "Back": "/app/files/" + n.S("id"), "Problem": err.Error(), "Old": err == errOld})
		}
		if err != nil {
			return err
		}
		return c.Go("/app/files/"+n.S("id"), "Saved.")
	})
	a.Member("GET /app/files/{id}/versions", "viewer", func(c *ctx) error {
		n, err := s.node(db, c, c.ID("id"), false)
		if err != nil {
			return err
		}
		if n.B("dir") {
			return platform.ErrNotFound
		}
		vs, err := db.All("SELECT v.*,COALESCE(u.name,'') AS who FROM versions v LEFT JOIN users u ON u.id=v.by_user WHERE node_id=? ORDER BY ver DESC", n.I("id"))
		if err != nil {
			return err
		}
		for _, v := range vs {
			v["Size"] = size(v.I("size"))
		}
		d := Row{"Title": n.S("name"), "N": n, "Rows": vs, "Crumbs": crumbs(db, spaceOf(n), n.I("parent_id")), "Write": n.I("user_id") > 0 || c.Can("editor")}
		if v, _ := db.One("SELECT * FROM versions WHERE node_id=? AND ver=?", n.I("id"), c.F("v")); v != nil && n.B("text") {
			old, e1 := s.read(v.S("blob"), maxText)
			cur, e2 := s.current(n)
			if e1 == nil && e2 == nil && isText(old) {
				d["Diff"], d["Of"] = diff(string(old), string(cur)), v.I("ver")
			}
		}
		return c.Render("versions", d)
	})
	a.Member("POST /app/files/{id}/versions", "viewer", func(c *ctx) error {
		id := c.ID("id")
		err := s.do(c.WSID(), func(t tx) error {
			n, err := s.node(t, c, id, true)
			if err != nil {
				return err
			}
			v, err := t.One("SELECT * FROM versions WHERE node_id=? AND ver=?", id, c.F("v"))
			if err != nil {
				return err
			}
			if v == nil {
				return platform.ErrNotFound
			}
			_, err = s.put(t, spaceOf(n), c.UID(), n.I("parent_id"), n.S("name"), v.S("blob"), v.I("size"), n.I("ver"), "Version "+v.S("ver")+" again")
			return err
		})
		if err != nil {
			return err
		}
		return c.Go(fmt.Sprintf("/app/files/%d", id), "The earlier version is back. The one before is still in the list.")
	})
	a.Member("POST /app/files/{id}/rename", "viewer", func(c *ctx) error {
		id := c.ID("id")
		err := s.do(c.WSID(), func(t tx) error {
			n, err := s.node(t, c, id, true)
			if err != nil {
				return err
			}
			return t.move(n, spaceOf(n), n.I("parent_id"), c.F("name"))
		})
		if err != nil {
			return err
		}
		return c.Go(fmt.Sprintf("/app/files/%d", id), "Renamed.")
	})
	a.Member("POST /app/files/many", "viewer", s.many)
	a.Member("POST /app/files/{id}/unpack", "viewer", func(c *ctx) error {
		n, err := s.node(db, c, c.ID("id"), true)
		if err != nil {
			return err
		}
		r, count, err := s.unpack(c, n)
		if err != nil {
			return err
		}
		return c.Go("/app/files/"+r.S("id"), fmt.Sprintf("%d files unpacked.", count))
	})
	// trash
	const bin = " FROM nodes n WHERE workspace_id=? AND user_id IN(?,?) AND trashed_at>0 AND trash_root=id"
	mine := func(c *ctx) []any {
		team := int64(0)
		if !c.Can("editor") {
			team = c.UID()
		}
		return []any{c.WSID(), c.UID(), team}
	}
	a.Member("GET /app/trash", "viewer", func(c *ctx) error {
		rs, err := db.All("SELECT n.*,(SELECT COUNT(*) FROM nodes k WHERE k.trash_root=n.id AND k.id<>n.id) AS kids"+bin+" ORDER BY trashed_at DESC,id DESC LIMIT 300", mine(c)...)
		if err != nil {
			return err
		}
		for _, r := range rs {
			r["Kind"], r["Size"], r["Days"] = kind(r.S("name")), size(r.I("size")), max(0, trashDays-(platform.Now()-r.I("trashed_at"))/86400)
		}
		return c.Render("trash", Row{"Title": "Trash", "Rows": rs})
	})
	a.Member("POST /app/trash/{id}", "viewer", func(c *ctx) error {
		msg := "Deleted for good."
		err := s.do(c.WSID(), func(t tx) error {
			n, err := t.One("SELECT n.*"+bin+" AND id=?", append(mine(c), c.ID("id"))...)
			if err != nil {
				return err
			}
			if n == nil {
				return platform.ErrNotFound
			}
			if c.F("do") == "restore" {
				name, err := t.restore(n)
				msg = name + " is back."
				return err
			}
			return t.forget("trash_root=? AND workspace_id=?", n.I("id"), c.WSID())
		})
		if err != nil {
			return err
		}
		return c.Go("/app/trash", msg)
	})
	a.Member("POST /app/trash/empty", "viewer", func(c *ctx) error {
		if err := s.do(c.WSID(), func(t tx) error {
			return t.forget("workspace_id=? AND user_id=? AND trashed_at>0", c.WSID(), c.UID())
		}); err != nil {
			return err
		}
		return c.Go("/app/trash", "Your trash is empty.")
	})
	a.Member("GET /app/storage", "viewer", func(c *ctx) error {
		used, lim := s.used(c.WSID())
		own := db.Int("SELECT COALESCE(SUM(size),0) FROM nodes WHERE workspace_id=? AND user_id=?", c.WSID(), c.UID())
		d := Row{"Title": "Storage", "Used": size(used), "UsedN": used, "Limit": lim, "LimitText": size(max(0, lim)), "Own": size(own)}
		if c.Can("manager") {
			rs, err := db.All(`SELECT n.user_id,COALESCE(u.name,'') AS name,COUNT(*) AS files,SUM(n.size) AS size,EXISTS(SELECT 1 FROM members m WHERE m.workspace_id=n.workspace_id AND m.user_id=n.user_id) AS here FROM nodes n LEFT JOIN users u ON u.id=n.user_id WHERE n.workspace_id=? AND dir=0 GROUP BY n.user_id ORDER BY SUM(n.size) DESC`, c.WSID())
			if err != nil {
				return err
			}
			for _, r := range rs {
				r["Size"], r["Gone"] = size(r.I("size")), r.I("user_id") > 0 && !r.B("here")
			}
			d["People"] = rs
		}
		return c.Render("storage", d)
	})
	a.Member("POST /app/storage/{id}/delete", "owner", func(c *ctx) error {
		if db.Int("SELECT COUNT(*) FROM members WHERE workspace_id=? AND user_id=?", c.WSID(), c.ID("id")) > 0 || c.ID("id") == 0 {
			return fail("Only the files of people who left can be deleted here.")
		}
		if err := s.do(c.WSID(), func(t tx) error {
			if _, err := t.Exec("DELETE FROM sites WHERE workspace_id=? AND user_id=?", c.WSID(), c.ID("id")); err != nil {
				return err
			}
			return t.forget("workspace_id=? AND user_id=?", c.WSID(), c.ID("id"))
		}); err != nil {
			return err
		}
		c.Audit("storage.delete", "Files of a person who left")
		return c.Go("/app/storage", "Deleted.")
	})
}

// write saves text from a form as a new version.
func (s *service) write(c *ctx, sp space, dir int64, name, text string, base int64) (Row, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if len(text) > maxText {
		return nil, fail("A text file can have %s.", size(maxText))
	}
	if _, err := cleanName(name); err != nil {
		return nil, err
	}
	blob, n, err := s.store(strings.NewReader(text), maxText)
	if err != nil {
		return nil, err
	}
	var r Row
	err = s.do(sp.ws, func(t tx) error {
		if dir > 0 { // the folder may have gone to the trash
			if _, err := s.node(t, c, dir, true); err != nil {
				return err
			}
		}
		r, err = s.put(t, sp, c.UID(), dir, name, blob, n, base, "")
		return err
	})
	if err != nil {
		_ = s.disk.Remove(blobPath(blob))
	}
	return r, err
}

func (s *service) current(n Row) ([]byte, error) {
	return s.read(s.blobOf(s.a.DB, n), maxText)
}

func (s *service) blobOf(q querier, n Row) string {
	v, _ := q.One("SELECT blob FROM versions WHERE node_id=? AND ver=?", n.I("id"), n.I("ver"))
	return v.S("blob")
}

// view shows one file. Text is escaped, web pages are cleaned, bitmaps are checked, everything else is a download.
func (s *service) view(c *ctx, n Row) error {
	db := s.a.DB
	d := Row{"Title": n.S("name"), "N": n, "Size": size(n.I("size")), "Kind": kind(n.S("name")), "Crumbs": crumbs(db, spaceOf(n), n.I("parent_id")), "Write": n.I("user_id") > 0 || c.Can("editor"), "Versions": db.Int("SELECT COUNT(*) FROM versions WHERE node_id=?", n.I("id")), "Folders": s.folders(c), "Where": strings.TrimSuffix(strings.TrimSuffix(s.shown(db, n), n.S("name")), "/"), "Zip": ext(n.S("name")) == "zip"}
	blob := s.blobOf(db, n)
	switch k := kind(n.S("name")); {
	case n.B("text"):
		b, err := s.read(blob, maxText)
		if err != nil {
			return err
		}
		text := string(b)
		switch ext(n.S("name")) {
		case "md":
			h, _ := Markdown(text, outLinks)
			d["Html"] = template.HTML(h)
		case "html", "htm":
			h, _ := Clean(text, outLinks)
			d["Html"], d["Web"] = template.HTML(h), true
		case "csv", "tsv":
			d["Table"] = preview(text, ext(n.S("name")) == "tsv")
		}
		d["Text"], d["Long"] = platform.Trunc(60000, text), len(text) > 60000
	case k == "image":
		b, err := s.read(blob, 512)
		if err != nil {
			return err
		}
		d["Image"] = picture(n.S("name"), b) != ""
	case k == "sound" || k == "film":
		d["Media"] = k
	}
	return c.Render("file", d)
}

// raw sends a file from the panel. Only checked bitmaps, sound and film are shown, the rest is downloaded.
func (s *service) raw(w http.ResponseWriter, r *http.Request, name, blob string, at int64, show bool) error {
	f, err := s.open(blob)
	if err != nil {
		return platform.ErrNotFound
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	h, k := w.Header(), kind(name)
	t := picture(name, head[:n])
	if t == "" && (k == "sound" || k == "film") {
		t = mimeOf(name)
	}
	if !show || t == "" || t == "application/octet-stream" {
		t = "application/octet-stream"
		h.Set("Content-Disposition", attachment(name))
	}
	h.Set("Content-Type", t)
	h.Set("Content-Security-Policy", "default-src 'none'; media-src 'self'; img-src 'self'; style-src 'unsafe-inline'; sandbox")
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("ETag", `"`+blob+`"`)
	http.ServeContent(w, r, "", time.Unix(at, 0), f)
	return nil
}

// many moves, copies or removes the chosen files. All of it happens or nothing.
func (s *service) many(c *ctx) error {
	_ = c.R.ParseForm()
	ids := []int64{}
	for _, v := range c.R.Form["id"] {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && !slices.Contains(ids, n) {
			ids = append(ids, n)
		}
	}
	if len(ids) == 0 || len(ids) > 500 {
		return fail("Choose between 1 and 500 files.")
	}
	do, back, msg := c.F("do"), "", ""
	err := s.do(c.WSID(), func(t tx) error {
		to, ns, err := where(c, c.F("to"))
		parent := int64(0)
		if do == "move" || do == "copy" {
			if err != nil {
				return err
			}
			if to.user == 0 && !c.Can("editor") {
				return platform.ErrForbidden
			}
			if parent, err = t.mkdirs(to, c.UID(), ns); err != nil {
				return err
			}
		}
		for _, id := range ids {
			n, err := s.node(t, c, id, do != "copy")
			if err != nil {
				return err
			}
			if back == "" {
				back = dirLink(spaceOf(n), n.I("parent_id"))
			}
			switch do {
			case "trash":
				err = t.trash(n)
				msg = "Moved to the trash. It stays there for 30 days."
			case "move":
				err = t.move(n, to, parent, n.S("name"))
				msg = "Moved to " + strings.TrimSuffix(to.prefix()+strings.Join(ns, "/"), "/") + "."
			case "copy":
				name := n.S("name")
				if o, _ := child(t, to, parent, name); o != nil && o.I("id") == id {
					e := path.Ext(name)
					name = strings.TrimSuffix(name, e) + " copy" + e
				}
				_, err = s.copy(t, n, to, c.UID(), parent, name)
				msg = "Copied."
			default:
				err = fail("Choose what to do.")
			}
			if err != nil {
				return err
			}
		}
		if msg == "Moved to ." {
			msg = "Moved to the top of your files."
		}
		return nil
	})
	if err != nil {
		return err
	}
	return c.Go(back, msg)
}

func ftsQuery(q string) string {
	out := []string{}
	for _, w := range strings.FieldsFunc(q, func(r rune) bool {
		return !(r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r > 127)
	}) {
		if len(out) < 12 {
			out = append(out, `"`+w+`"*`)
		}
	}
	return strings.Join(out, " ")
}

// lookup searches names and the first 200 KB of text files.
func (s *service) lookup(ws, uid int64, q string, limit int) ([]Row, error) {
	fq := ftsQuery(q)
	if fq == "" {
		return nil, nil
	}
	rs, err := s.a.DB.All("SELECT n.*,snippet(nodes_fts,1,char(1),char(2),'…',18) AS bit FROM nodes_fts f JOIN nodes n ON n.id=f.rowid WHERE nodes_fts MATCH ? AND n.workspace_id=? AND n.user_id IN(0,?) AND n.trashed_at=0 ORDER BY bm25(nodes_fts,8,1) LIMIT ?", fq, ws, uid, limit)
	for _, r := range rs {
		r["Kind"], r["Path"] = kind(r.S("name")), s.shown(s.a.DB, r)
		bit := template.HTMLEscapeString(r.S("bit"))
		if !strings.Contains(bit, "\x01") {
			bit = ""
		}
		r["Bit"] = template.HTML(strings.NewReplacer("\x01", "<mark>", "\x02", "</mark>").Replace(bit))
	}
	return rs, err
}

func (s *service) search(c *ctx, q string) error {
	q = platform.Trunc(200, q)
	rs, err := s.lookup(c.WSID(), c.UID(), q, 60)
	if err != nil {
		return err
	}
	return c.Render("search", Row{"Title": "Search", "Q": q, "Rows": rs})
}

// ---- upload ----

const chunk = 4 << 20

func (s *service) uploadRoutes() {
	a, db := s.a, s.a.DB
	answer := func(c *ctx, err error, ok Row) error {
		var u platform.UserError
		switch {
		case err == nil:
			return c.JSON(200, ok)
		case errors.As(err, &u):
			return c.JSON(422, Row{"error": u.Error()})
		case errors.Is(err, platform.ErrForbidden):
			return c.JSON(403, Row{"error": "Your role does not include this."})
		case errors.Is(err, platform.ErrNotFound):
			return c.JSON(404, Row{"error": "The folder is no longer there."})
		}
		slog.Error("upload", "err", err)
		return c.JSON(500, Row{"error": "Something went wrong."})
	}
	a.Member("POST /app/upload", "viewer", func(c *ctx) error {
		tok := platform.Token(20)
		n := Row{"n": c.F("size")}.I("n")
		err := s.do(c.WSID(), func(t tx) error {
			sp, dir, err := s.place(t, c, c.F("dir"), true)
			if err != nil {
				return err
			}
			// a dropped folder sends the path of each file
			ns, err := split(c.F("name"))
			if err != nil {
				return err
			}
			if len(ns) == 0 || n < 0 {
				return fail("Give the file a name.")
			}
			if n > maxFile {
				return fail("%s is larger than %s.", ns[len(ns)-1], size(maxFile))
			}
			if t.Int("SELECT COUNT(*) FROM uploads WHERE user_id=?", c.UID()) >= 50 {
				return fail("50 uploads are unfinished. Try again in a while.")
			}
			for _, d := range ns[:len(ns)-1] {
				r, err := t.mkdir(sp, c.UID(), dir, d)
				if err != nil {
					return err
				}
				dir = r.I("id")
			}
			if err := s.room(t, sp.ws, n); err != nil {
				return err
			}
			_, err = t.Insert("uploads", Row{"token": tok, "workspace_id": sp.ws, "user_id": c.UID(), "space": sp.user, "parent_id": dir, "name": ns[len(ns)-1], "size": n, "created_at": platform.Now()})
			return err
		})
		return answer(c, err, Row{"token": tok, "chunk": chunk})
	})
	a.Member("POST /app/upload/{token}", "viewer", func(c *ctx) error {
		tok := c.R.PathValue("token")
		if _, taken := s.busy.LoadOrStore("up:"+tok, true); taken {
			return answer(c, fail("This upload is already running."), nil)
		}
		defer s.busy.Delete("up:" + tok)
		up, err := db.One("SELECT * FROM uploads WHERE token=? AND user_id=? AND workspace_id=?", tok, c.UID(), c.WSID())
		if err != nil || up == nil {
			return answer(c, errors.Join(err, platform.ErrNotFound), nil)
		}
		got, total := up.I("got"), up.I("size")
		if (Row{"at": c.R.URL.Query().Get("at")}).I("at") != got {
			return c.JSON(409, Row{"error": "Continue at the right place.", "got": got})
		}
		f, err := s.disk.OpenFile("uploads/"+tok, os.O_WRONLY|os.O_CREATE, 0o600)
		if err != nil {
			return answer(c, err, nil)
		}
		defer f.Close()
		if _, err = f.Seek(got, io.SeekStart); err != nil {
			return answer(c, err, nil)
		}
		n, err := io.Copy(f, io.LimitReader(c.R.Body, total-got+1))
		if err != nil {
			return answer(c, fail("The connection broke. Continue at %d.", got), nil)
		}
		if got += n; got > total {
			return answer(c, fail("More data arrived than announced."), nil)
		}
		if _, err = db.Run("UPDATE uploads SET got=? WHERE token=?", got, tok); err != nil {
			return answer(c, err, nil)
		}
		if got < total {
			return answer(c, nil, Row{"got": got})
		}
		r, err := s.finish(c, up)
		return answer(c, err, Row{"got": got, "id": r.I("id")})
	})
	// without scripts: one small file in one request
	a.Member("POST /app/upload/small", "viewer", func(c *ctx) error {
		f, h, err := c.R.FormFile("file")
		if err != nil {
			return fail("Choose a file of up to 5 MB. Larger files need JavaScript, which sends them in pieces.")
		}
		defer f.Close()
		sp, dir, err := s.place(db, c, c.F("dir"), true)
		if err != nil {
			return err
		}
		blob, n, err := s.store(f, 5<<20)
		if err != nil {
			return err
		}
		if err = s.do(c.WSID(), func(t tx) error {
			_, err := s.put(t, sp, c.UID(), dir, path.Base(strings.ReplaceAll(h.Filename, "\\", "/")), blob, n, -1, "Upload")
			return err
		}); err != nil {
			_ = s.disk.Remove(blobPath(blob))
			return err
		}
		return c.Go(dirLink(sp, dir), "Uploaded.")
	})
}

// finish turns a complete upload into a file. Its reserved room is released in the same step that uses it.
func (s *service) finish(c *ctx, up Row) (Row, error) {
	tok, blob := up.S("token"), newBlob()
	if err := s.disk.MkdirAll("blobs/"+blob[:2], 0o700); err != nil {
		return nil, err
	}
	if err := s.disk.Rename("uploads/"+tok, blobPath(blob)); err != nil {
		return nil, err
	}
	var r Row
	err := s.do(c.WSID(), func(t tx) error {
		if n, err := t.Run("DELETE FROM uploads WHERE token=?", tok); err != nil || n == 0 {
			return errors.Join(err, platform.ErrNotFound)
		}
		sp, dir := space{c.WSID(), up.I("space")}, up.I("parent_id")
		if dir > 0 {
			if _, err := s.node(t, c, dir, true); err != nil {
				return err
			}
		} else if sp.user == 0 && !c.Can("editor") {
			return platform.ErrForbidden
		}
		var err error
		r, err = s.put(t, sp, c.UID(), dir, up.S("name"), blob, up.I("size"), -1, "Upload")
		return err
	})
	if err != nil {
		_ = s.disk.Remove(blobPath(blob))
		_, _ = s.a.DB.Run("DELETE FROM uploads WHERE token=?", tok)
	}
	return r, err
}

// ---- archives ----

const (
	maxUnpacked = 500 << 20
	maxRatio    = 200
)

// unpack opens a zip archive into a new folder next to it. Every limit counts real bytes, not what the archive claims.
func (s *service) unpack(c *ctx, n Row) (Row, int, error) {
	if ext(n.S("name")) != "zip" {
		return nil, 0, fail("Only zip archives can be unpacked.")
	}
	if !s.a.Allow(fmt.Sprintf("zip:%d", c.UID()), 20, time.Minute) {
		return nil, 0, fail("Wait a minute before the next archive.")
	}
	f, err := s.open(s.blobOf(s.a.DB, n))
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	bad := fail("This is not a zip archive that can be read.")
	z, err := zip.NewReader(f, n.I("size"))
	if err != nil {
		return nil, 0, bad
	}
	if len(z.File) > maxTree {
		return nil, 0, fail("The archive has more than 2,000 entries.")
	}
	type entry struct {
		names []string
		blob  string
		size  int64
		dir   bool
	}
	list, blobs, total := []entry{}, []string{}, int64(0)
	ok := false
	defer func() {
		if !ok {
			for _, b := range blobs {
				_ = s.disk.Remove(blobPath(b))
			}
		}
	}()
	room := int64(maxUnpacked)
	if used, lim := s.used(c.WSID()); lim >= 0 {
		room = min(room, max(0, lim-used))
	}
	for _, e := range z.File {
		mode := e.Mode()
		if !mode.IsDir() && !mode.IsRegular() {
			return nil, 0, fail("The archive contains a link or a special file (%s). Nothing was unpacked.", platform.Trunc(80, strings.ToValidUTF8(e.Name, "?")))
		}
		if strings.HasPrefix(e.Name, "/") || strings.Contains(e.Name, "\\") || slices.Contains(strings.Split(e.Name, "/"), "..") || strings.Contains(e.Name, ":") && len(e.Name) > 1 && e.Name[1] == ':' {
			return nil, 0, fail("The archive contains a path that leaves its folder. Nothing was unpacked.")
		}
		ns, err := split(e.Name)
		if err != nil {
			return nil, 0, fail("The archive contains a name that cannot be used here. Nothing was unpacked.")
		}
		if len(ns) == 0 || ns[0] == "__MACOSX" {
			continue
		}
		if mode.IsDir() {
			list = append(list, entry{names: ns, dir: true})
			continue
		}
		r, err := e.Open()
		if err != nil {
			return nil, 0, bad
		}
		limit := min(int64(maxFile), room-total, max(1<<20, int64(min(e.CompressedSize64, uint64(n.I("size"))))*maxRatio))
		blob, sz, err := s.store(r, max(0, limit))
		_ = r.Close()
		if err != nil {
			if isUser(err) {
				return nil, 0, fail("The archive is larger inside than it may be: %s for one file, %s in all, and not more than your free space. Nothing was unpacked.", size(maxFile), size(maxUnpacked))
			}
			return nil, 0, bad
		}
		blobs, total = append(blobs, blob), total+sz
		list = append(list, entry{names: ns, blob: blob, size: sz})
	}
	if len(blobs) == 0 {
		return nil, 0, fail("The archive is empty.")
	}
	var top Row
	err = s.do(c.WSID(), func(t tx) error {
		if _, err := s.node(t, c, n.I("id"), true); err != nil {
			return err
		}
		sp, base := spaceOf(n), strings.TrimSuffix(n.S("name"), path.Ext(n.S("name")))
		name := base
		for i := 2; ; i++ {
			o, err := child(t, sp, n.I("parent_id"), name)
			if err != nil {
				return err
			}
			if o == nil {
				break
			}
			name = fmt.Sprintf("%s (%d)", base, i)
		}
		if top, err = t.mkdir(sp, c.UID(), n.I("parent_id"), name); err != nil {
			return err
		}
		for _, e := range list {
			dir, ns := top.I("id"), e.names
			if !e.dir {
				ns = ns[:len(ns)-1]
			}
			for _, d := range ns {
				r, err := t.mkdir(sp, c.UID(), dir, d)
				if err != nil {
					return err
				}
				dir = r.I("id")
			}
			if !e.dir {
				if _, err := s.put(t, sp, c.UID(), dir, e.names[len(e.names)-1], e.blob, e.size, 0, "From "+n.S("name")); err != nil {
					if err == errOld {
						return fail("The archive contains two files with the same name. Nothing was unpacked.")
					}
					return err
				}
			}
		}
		return nil
	})
	ok = err == nil
	return top, len(blobs), err
}

// pack sends a folder as a zip archive.
func (s *service) pack(c *ctx, n Row) error {
	if !n.B("dir") {
		return platform.ErrNotFound
	}
	all, err := under(s.a.DB, n.I("id"), maxTree+1)
	if err != nil {
		return err
	}
	if len(all) > maxTree {
		return fail("The folder has more than 2,000 files. Download it in parts.")
	}
	h := c.W.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", attachment(n.S("name")+".zip"))
	z := zip.NewWriter(c.W)
	for _, x := range all[1:] {
		if x.B("dir") {
			if _, err := z.Create(x.S("path") + "/"); err != nil {
				return nil
			}
			continue
		}
		w, err := z.CreateHeader(&zip.FileHeader{Name: x.S("path"), Method: zip.Deflate, Modified: time.Unix(x.I("updated_at"), 0)})
		if err != nil {
			return nil
		}
		f, err := s.open(x.S("blob"))
		if err != nil {
			slog.Error("archive", "err", err)
			panic(http.ErrAbortHandler) // a cut download is better than one that looks complete
		}
		_, err = io.Copy(w, f)
		_ = f.Close()
		if err != nil {
			panic(http.ErrAbortHandler)
		}
	}
	_ = z.Close()
	return nil
}

// ---- comparing texts ----

type change struct{ Kind, Text string }

// diff compares two texts line by line.
func diff(a, b string) []change {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	pre := 0
	for pre < len(x) && pre < len(y) && x[pre] == y[pre] {
		pre++
	}
	post := 0
	for post < len(x)-pre && post < len(y)-pre && x[len(x)-1-post] == y[len(y)-1-post] {
		post++
	}
	mx, my := x[pre:len(x)-post], y[pre:len(y)-post]
	out := []change{}
	if pre > 0 {
		for _, l := range x[max(0, pre-2):pre] {
			out = append(out, change{"same", l})
		}
	}
	if len(mx)*len(my) > 4_000_000 {
		for _, l := range mx {
			out = append(out, change{"gone", l})
		}
		for _, l := range my {
			out = append(out, change{"new", l})
		}
		return out
	}
	w := len(my) + 1
	t := make([]int32, (len(mx)+1)*w)
	for i := len(mx) - 1; i >= 0; i-- {
		for j := len(my) - 1; j >= 0; j-- {
			if mx[i] == my[j] {
				t[i*w+j] = t[(i+1)*w+j+1] + 1
			} else {
				t[i*w+j] = max(t[(i+1)*w+j], t[i*w+j+1])
			}
		}
	}
	i, j := 0, 0
	for i < len(mx) || j < len(my) {
		switch {
		case i < len(mx) && j < len(my) && mx[i] == my[j]:
			out = append(out, change{"same", mx[i]})
			i, j = i+1, j+1
		case i < len(mx) && (j == len(my) || t[(i+1)*w+j] >= t[i*w+j+1]):
			out = append(out, change{"gone", mx[i]})
			i++
		default:
			out = append(out, change{"new", my[j]})
			j++
		}
	}
	for _, l := range x[len(x)-post : min(len(x), len(x)-post+2)] {
		out = append(out, change{"same", l})
	}
	return out
}
