package app

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/imranbru99/zo-computer-alternative-source-code/internal/platform"
)

// apiRoutes opens the team shelf and the team tables to workspace keys. Private files stay out of reach.
func (s *service) apiRoutes() {
	a, db := s.a, s.a.DB
	team := func(c *ctx) space { return space{c.WSID(), 0} }
	at := func(c *ctx) string {
		p := c.R.URL.Query().Get("path")
		p, _ = cutFold(strings.TrimPrefix(p, "/"), teamFolder+"/")
		return p
	}
	show := func(n Row, p string) Row {
		r := Row{"path": p, "folder": n.B("dir"), "updated_at": n.I("updated_at")}
		if !n.B("dir") {
			r["size"], r["version"] = n.I("size"), n.I("ver")
		}
		return r
	}
	a.API("GET /api/v1/files", "viewer", func(c *ctx) error {
		p := at(c)
		n, err := find(db, team(c), p)
		if err != nil {
			return err
		}
		if n == nil && strings.Trim(p, "/ ") != "" || n != nil && !n.B("dir") {
			return platform.ErrNotFound
		}
		rs, err := db.All("SELECT * FROM nodes WHERE workspace_id=? AND user_id=0 AND parent_id=?"+live+" ORDER BY dir DESC,lname LIMIT 5000", c.WSID(), n.I("id"))
		if err != nil {
			return err
		}
		pre := ""
		if n != nil {
			pre = pathOf(db, n) + "/"
		}
		out := []Row{}
		for _, r := range rs {
			out = append(out, show(r, pre+r.S("name")))
		}
		return c.JSON(200, Row{"data": out})
	})
	a.API("GET /api/v1/files/content", "viewer", func(c *ctx) error {
		n, err := find(db, team(c), at(c))
		if err != nil {
			return err
		}
		if n == nil || n.B("dir") {
			return platform.ErrNotFound
		}
		return s.raw(c.W, c.R, n.S("name"), s.blobOf(db, n), n.I("updated_at"), false)
	})
	a.API("PUT /api/v1/files/content", "editor", func(c *ctx) error {
		ns, err := split(at(c))
		if err != nil {
			return err
		}
		if len(ns) == 0 {
			return fail("Send the path of the file as ?path=Folder/name.txt.")
		}
		base := int64(-1)
		if v := c.R.URL.Query().Get("version"); v != "" {
			base = Row{"v": v}.I("v")
		}
		blob, n, err := s.store(c.R.Body, 5<<20)
		if err != nil {
			var big *http.MaxBytesError
			if errors.As(err, &big) {
				return fail("A request can carry 5 MB.")
			}
			return err
		}
		var r Row
		if err = s.do(c.WSID(), func(t tx) error {
			dir, err := t.mkdirs(team(c), c.UID(), ns[:len(ns)-1])
			if err != nil {
				return err
			}
			r, err = s.put(t, team(c), c.UID(), dir, ns[len(ns)-1], blob, n, base, "API")
			return err
		}); err != nil {
			_ = s.disk.Remove(blobPath(blob))
			if err == errOld {
				return c.JSON(409, Row{"error": err.Error()})
			}
			return err
		}
		return c.JSON(200, show(r, strings.Join(ns, "/")))
	})
	a.API("DELETE /api/v1/files", "editor", func(c *ctx) error {
		return s.do(c.WSID(), func(t tx) error {
			n, err := find(t, team(c), at(c))
			if err != nil {
				return err
			}
			if n == nil {
				return platform.ErrNotFound
			}
			if err := t.trash(n); err != nil {
				return err
			}
			return c.JSON(200, Row{"trashed": pathOf(t, n)})
		})
	})
	sheet := func(q querier, c *ctx) (Row, []col, error) {
		x, err := q.One("SELECT * FROM sheets WHERE workspace_id=? AND user_id=0 AND lname=?", c.WSID(), strings.ToLower(c.R.PathValue("name")))
		if err == nil && x == nil {
			err = platform.ErrNotFound
		}
		if err != nil {
			return nil, nil, err
		}
		ks, err := cols(q, x.I("id"))
		return x, ks, err
	}
	a.API("GET /api/v1/tables", "viewer", func(c *ctx) error {
		rs, err := db.All("SELECT id,name,updated_at FROM sheets WHERE workspace_id=? AND user_id=0 ORDER BY lname", c.WSID())
		if err != nil {
			return err
		}
		for _, r := range rs {
			names := []string{}
			ks, _ := cols(db, r.I("id"))
			for _, k := range ks {
				names = append(names, k.Name)
			}
			r["columns"] = names
			delete(r, "id")
		}
		return c.JSON(200, Row{"data": rs})
	})
	a.API("GET /api/v1/tables/{name}", "viewer", func(c *ctx) error {
		x, ks, err := sheet(db, c)
		if err != nil {
			return err
		}
		ls, err := rows(db, x.I("id"), " AND (?=0 OR id<?)", 200, 0, Row{"b": c.F("before")}.I("b"), Row{"b": c.F("before")}.I("b"))
		if err != nil {
			return err
		}
		out := []Row{}
		for _, l := range ls {
			m := Row{}
			for _, k := range ks {
				m[k.Name] = l.In(k)
			}
			out = append(out, Row{"id": l.ID, "created_at": l.At, "values": m})
		}
		return c.JSON(200, Row{"data": out})
	})
	a.API("POST /api/v1/tables/{name}", "editor", func(c *ctx) error {
		raw := map[string]any{}
		b, err := io.ReadAll(c.R.Body)
		if err != nil || json.Unmarshal(b, &raw) != nil {
			return fail("Send a JSON object from column name to value.")
		}
		var id int64
		err = s.do(c.WSID(), func(t tx) error {
			x, ks, err := sheet(t, c)
			if err != nil {
				return err
			}
			vals := map[string]string{}
			for k, v := range raw {
				ok := false
				for _, h := range ks {
					ok = ok || strings.EqualFold(h.Name, k)
				}
				if !ok {
					return fail("The table has no column named %s.", platform.Trunc(60, k))
				}
				switch v := v.(type) {
				case string:
					vals[strings.ToLower(k)] = v
				case nil:
				case bool, float64:
					j, _ := json.Marshal(v)
					vals[strings.ToLower(k)] = string(j)
				default:
					return fail("%s needs a text, a number or true or false.", platform.Trunc(60, k))
				}
			}
			d, err := cells(ks, func(k col) string { return vals[strings.ToLower(k.Name)] })
			if err != nil {
				return err
			}
			id, err = t.addRow(x.I("id"), d, "api", true)
			return err
		})
		if err != nil {
			return err
		}
		return c.JSON(201, Row{"id": id})
	})
}
