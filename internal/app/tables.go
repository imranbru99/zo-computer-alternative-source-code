package app

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/imranbru99/zo-computer-alternative-source-code/internal/platform"
)

const (
	maxCols   = 30
	maxRows   = 20000
	maxCell   = 5000
	formPause = 2 // seconds that a person needs at least to fill a form
)

var colKinds = []string{"text", "long", "number", "date", "email", "choice", "yes"}

type col struct {
	ID                       int64
	Name, Kind               string
	Choices                  []string
	Required, InForm, InView bool
}

type line struct {
	ID, Rev, At int64
	Cells       map[string]string // by column id
	Source      string
	Shown       bool
}

// In returns the cell of a column.
func (l line) In(c col) string { return l.Cells[strconv.FormatInt(c.ID, 10)] }

// Key is the name of the form field of a column.
func (c col) Key() string { return "f" + strconv.FormatInt(c.ID, 10) }

func (s *service) sheet(q querier, c *ctx, id int64, write bool) (Row, error) {
	x, err := q.One("SELECT * FROM sheets WHERE id=? AND workspace_id=? AND user_id IN(0,?)", id, c.WSID(), c.UID())
	if err != nil {
		return nil, err
	}
	if x == nil {
		return nil, platform.ErrNotFound
	}
	if write && x.I("user_id") == 0 && !c.Can("editor") {
		return nil, platform.ErrForbidden
	}
	return x, nil
}

func sheetByName(q querier, ws, uid int64, name string) (Row, error) {
	owner := uid
	if n, ok := cutFold(name, teamFolder+"/"); ok {
		owner, name = 0, n
	}
	return q.One("SELECT * FROM sheets WHERE workspace_id=? AND lname=? AND user_id IN(0,?) ORDER BY user_id=? DESC LIMIT 1", ws, strings.ToLower(strings.TrimSpace(name)), owner, owner)
}

func cutFold(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return s, false
}

func cols(q querier, sheet int64) ([]col, error) {
	rs, err := q.All("SELECT * FROM sheet_cols WHERE sheet_id=? ORDER BY pos,id", sheet)
	out := []col{}
	for _, r := range rs {
		k := col{ID: r.I("id"), Name: r.S("name"), Kind: r.S("kind"), Required: r.B("required"), InForm: r.B("in_form"), InView: r.B("in_view")}
		if r.S("choices") != "" {
			k.Choices = strings.Split(r.S("choices"), "\n")
		}
		out = append(out, k)
	}
	return out, err
}

func toLine(r Row) line {
	l := line{ID: r.I("id"), Rev: r.I("rev"), At: r.I("created_at"), Source: r.S("source"), Shown: r.B("shown"), Cells: map[string]string{}}
	_ = json.Unmarshal([]byte(r.S("data")), &l.Cells)
	return l
}

func rows(q querier, sheet int64, where string, limit, offset int, args ...any) ([]line, error) {
	rs, err := q.All("SELECT * FROM sheet_rows WHERE sheet_id=?"+where+" ORDER BY id DESC LIMIT ? OFFSET ?", append(append([]any{sheet}, args...), limit, offset)...)
	out := []line{}
	for _, r := range rs {
		out = append(out, toLine(r))
	}
	return out, err
}

// cell checks one value against the kind of its column.
func cell(k col, v string) (string, error) {
	v = strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(v, "\r\n", "\n"), ""))
	if v == "" {
		if k.Required {
			return "", fail("Fill in “%s”.", k.Name)
		}
		return "", nil
	}
	if len(v) > maxCell || k.Kind != "long" && len(v) > 500 {
		return "", fail("“%s” is too long.", k.Name)
	}
	switch k.Kind {
	case "number":
		f, err := strconv.ParseFloat(strings.Replace(v, ",", ".", 1), 64)
		if err != nil || f != f || f > 1e15 || f < -1e15 {
			return "", fail("“%s” needs a number.", k.Name)
		}
		return strconv.FormatFloat(f, 'f', -1, 64), nil
	case "date":
		if _, err := time.Parse(time.DateOnly, v); err != nil {
			return "", fail("“%s” needs a date like 2026-05-31.", k.Name)
		}
	case "email":
		if m, err := mail.ParseAddress(v); err != nil || m.Address != v {
			return "", fail("“%s” needs an email address.", k.Name)
		}
	case "choice":
		for _, o := range k.Choices {
			if strings.EqualFold(o, v) {
				return o, nil
			}
		}
		return "", fail("Choose one of the offered values for “%s”.", k.Name)
	case "yes":
		if slices.Contains([]string{"yes", "1", "on", "true"}, strings.ToLower(v)) {
			return "yes", nil
		}
		return "no", nil
	case "text":
		v = strings.ReplaceAll(v, "\n", " ")
	}
	return v, nil
}

// cells reads a whole row. Unknown columns are an error, so that a typing mistake is not lost.
func cells(ks []col, get func(col) string) (string, error) {
	m := map[string]string{}
	for _, k := range ks {
		v, err := cell(k, get(k))
		if err != nil {
			return "", err
		}
		if v != "" {
			m[strconv.FormatInt(k.ID, 10)] = v
		}
	}
	if len(m) == 0 {
		return "", fail("Fill in at least one field.")
	}
	b, err := json.Marshal(m)
	return string(b), err
}

func (t tx) addRow(sheet int64, data, source string, shown bool) (int64, error) {
	if t.Int("SELECT COUNT(*) FROM sheet_rows WHERE sheet_id=?", sheet) >= maxRows {
		return 0, fail("A table can have 20,000 rows.")
	}
	now := platform.Now()
	id, err := t.Insert("sheet_rows", Row{"sheet_id": sheet, "data": data, "source": source, "shown": shown, "created_at": now, "updated_at": now})
	if err != nil {
		return 0, err
	}
	_, err = t.Exec("UPDATE sheets SET updated_at=? WHERE id=?", now, sheet)
	return id, err
}

func (t tx) newSheet(sp space, by int64, name string, ks []col) (int64, error) {
	name, err := cleanName(name)
	if err != nil {
		return 0, err
	}
	if len(ks) == 0 || len(ks) > maxCols {
		return 0, fail("A table needs 1 to 30 columns.")
	}
	if t.Int("SELECT COUNT(*) FROM sheets WHERE workspace_id=? AND user_id=? AND lname=?", sp.ws, sp.user, strings.ToLower(name)) > 0 {
		return 0, fail("There is already a table named %s.", name)
	}
	if t.Int("SELECT COUNT(*) FROM sheets WHERE workspace_id=?", sp.ws) >= 500 {
		return 0, fail("A workspace can have 500 tables.")
	}
	now := platform.Now()
	id, err := t.Insert("sheets", Row{"workspace_id": sp.ws, "user_id": sp.user, "name": name, "lname": strings.ToLower(name), "form_token": platform.Token(16), "view_token": platform.Token(16), "form_title": name, "created_by": by, "created_at": now, "updated_at": now})
	if err != nil {
		return 0, err
	}
	for i, k := range ks {
		if err := t.addCol(id, i, k); err != nil {
			return 0, err
		}
	}
	return id, nil
}

func (t tx) addCol(sheet int64, pos int, k col) error {
	n, err := cleanName(k.Name)
	if err != nil {
		return err
	}
	if k.Kind == "" {
		k.Kind = "text"
	}
	if len([]rune(n)) > 80 || strings.ContainsAny(n, "{}=,") {
		return fail("A column name can have 80 characters, without commas, braces and equals signs.")
	}
	if !slices.Contains(colKinds, k.Kind) || k.Kind == "choice" && len(k.Choices) == 0 {
		return fail("Choose a kind for %s. A choice needs its values.", n)
	}
	if t.Int("SELECT COUNT(*) FROM sheet_cols WHERE sheet_id=? AND lower(name)=lower(?)", sheet, n) > 0 {
		return fail("The column %s is there twice.", n)
	}
	_, err = t.Insert("sheet_cols", Row{"sheet_id": sheet, "pos": pos, "name": n, "kind": k.Kind, "choices": strings.Join(k.Choices, "\n"), "required": k.Required, "in_form": true})
	return err
}

func choices(s string) []string {
	out := []string{}
	for _, v := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(out, v) && len(out) < 100 {
			out = append(out, platform.Trunc(100, v))
		}
	}
	return out
}

// preview reads the first rows of a CSV file for display.
func preview(text string, tab bool) [][]string {
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(text, "\ufeff")))
	r.FieldsPerRecord, r.LazyQuotes = -1, true
	first, _, _ := strings.Cut(text, "\n")
	if tab {
		r.Comma = '\t'
	} else if strings.Count(first, ";") > strings.Count(first, ",") {
		r.Comma = ';'
	}
	out := [][]string{}
	for len(out) < 101 {
		rec, err := r.Read()
		if err != nil {
			break
		}
		out = append(out, rec[:min(len(rec), maxCols)])
	}
	return out
}

func csvCell(v string) string {
	if formulaStart(v) {
		if _, err := strconv.ParseFloat(v, 64); err != nil {
			return "'" + v
		}
	}
	return v
}

func (s *service) sheetRoutes() {
	a, db := s.a, s.a.DB
	a.Member("GET /app/tables", "viewer", func(c *ctx) error {
		rs, err := db.All("SELECT s.*,(SELECT COUNT(*) FROM sheet_rows r WHERE r.sheet_id=s.id) AS n,(SELECT COUNT(*) FROM sheet_rows r WHERE r.sheet_id=s.id AND shown=0) AS waiting FROM sheets s WHERE workspace_id=? AND user_id IN(0,?) ORDER BY name", c.WSID(), c.UID())
		if err != nil {
			return err
		}
		return c.Render("tables", Row{"Title": "Tables", "Rows": rs, "Edit": c.Can("editor")})
	})
	a.Member("POST /app/tables", "viewer", func(c *ctx) error {
		sp := space{c.WSID(), c.UID()}
		if c.F("team") == "1" {
			if !c.Can("editor") {
				return platform.ErrForbidden
			}
			sp.user = 0
		}
		ks, lines := []col{}, [][]string{}
		if f, _, err := c.R.FormFile("file"); err == nil {
			defer f.Close()
			b, err := io.ReadAll(io.LimitReader(f, 5<<20))
			if err != nil {
				return err
			}
			if lines, err = readCSV(b); err != nil {
				return err
			}
			for _, h := range lines[0] {
				ks = append(ks, col{Name: strings.NewReplacer(",", " ", "=", " ", "{", "(", "}", ")").Replace(h), Kind: "text"})
			}
			lines = lines[1:]
			guess(ks, lines)
		} else {
			for _, n := range choices(c.F("columns")) {
				ks = append(ks, col{Name: n, Kind: "text"})
			}
		}
		var id int64
		err := s.do(c.WSID(), func(t tx) error {
			var err error
			if id, err = t.newSheet(sp, c.UID(), c.F("name"), ks); err != nil {
				return err
			}
			made, err := cols(t, id)
			if err != nil {
				return err
			}
			return t.addLines(id, made, lines)
		})
		if err != nil {
			return err
		}
		return c.Go(fmt.Sprintf("/app/tables/%d", id), "Table created.")
	})
	a.Member("GET /app/tables/{id}", "viewer", func(c *ctx) error {
		x, err := s.sheet(db, c, c.ID("id"), false)
		if err != nil {
			return err
		}
		ks, err := cols(db, x.I("id"))
		if err != nil {
			return err
		}
		const per = 100
		pg, _ := strconv.Atoi(c.F("page"))
		pg = min(max(pg, 1), 1000)
		w, args := "", []any{}
		if q := c.F("q"); q != "" {
			w, args = " AND EXISTS(SELECT 1 FROM json_each(data) j WHERE j.value LIKE '%'||?||'%')", []any{platform.Trunc(100, q)}
		}
		if c.F("waiting") == "1" {
			w += " AND shown=0"
		}
		ls, err := rows(db, x.I("id"), w, per+1, (pg-1)*per, args...)
		if err != nil {
			return err
		}
		more := len(ls) > per
		if more {
			ls = ls[:per]
		}
		base := a.Cfg.BaseURL
		return c.Render("table", Row{"Title": x.S("name"), "X": x, "Cols": ks, "Rows": ls, "Q": c.F("q"), "Waiting": c.F("waiting"), "Page": pg, "More": more, "Total": db.Int("SELECT COUNT(*) FROM sheet_rows WHERE sheet_id=?", x.I("id")), "Hidden": db.Int("SELECT COUNT(*) FROM sheet_rows WHERE sheet_id=? AND shown=0", x.I("id")), "Write": x.I("user_id") > 0 || c.Can("editor"), "Edit": c.Can("editor"), "FormURL": base + "/f/" + x.S("form_token"), "ViewURL": base + "/t/" + x.S("view_token"), "Kinds": colKinds})
	})
	a.Member("GET /app/tables/{id}/csv", "viewer", func(c *ctx) error {
		x, err := s.sheet(db, c, c.ID("id"), false)
		if err != nil {
			return err
		}
		ks, err := cols(db, x.I("id"))
		if err != nil {
			return err
		}
		ls, err := rows(db, x.I("id"), "", maxRows, 0)
		if err != nil {
			return err
		}
		c.W.Header().Set("Content-Type", "text/csv; charset=utf-8")
		c.W.Header().Set("Content-Disposition", attachment(x.S("name")+".csv"))
		w := csv.NewWriter(c.W)
		head := []string{}
		for _, k := range ks {
			head = append(head, csvCell(k.Name))
		}
		_ = w.Write(append(head, "Added"))
		slices.Reverse(ls)
		for _, l := range ls {
			rec := []string{}
			for _, k := range ks {
				rec = append(rec, csvCell(l.In(k)))
			}
			_ = w.Write(append(rec, time.Unix(l.At, 0).UTC().Format("2006-01-02 15:04")))
		}
		w.Flush()
		return nil
	})
	a.Member("POST /app/tables/{id}/import", "viewer", func(c *ctx) error {
		f, _, err := c.R.FormFile("file")
		if err != nil {
			return fail("Choose a CSV file of up to 5 MB.")
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, 5<<20))
		if err != nil {
			return err
		}
		ls, err := readCSV(b)
		if err != nil {
			return err
		}
		err = s.do(c.WSID(), func(t tx) error {
			x, err := s.sheet(t, c, c.ID("id"), true)
			if err != nil {
				return err
			}
			ks, err := cols(t, x.I("id"))
			if err != nil {
				return err
			}
			order := []col{}
			for _, h := range ls[0] {
				i := slices.IndexFunc(ks, func(k col) bool { return strings.EqualFold(k.Name, strings.TrimSpace(h)) })
				if i < 0 && strings.EqualFold(strings.TrimSpace(h), "added") {
					order = append(order, col{})
					continue
				}
				if i < 0 {
					return fail("The table has no column named %s. Nothing was imported.", platform.Trunc(60, h))
				}
				order = append(order, ks[i])
			}
			return t.addLines(x.I("id"), order, ls[1:])
		})
		if err != nil {
			return err
		}
		return c.Go("/app/tables/"+c.R.PathValue("id"), fmt.Sprintf("%d rows imported.", len(ls)-1))
	})
	a.Member("POST /app/tables/{id}/rows", "viewer", func(c *ctx) error {
		id := c.ID("id")
		err := s.do(c.WSID(), func(t tx) error {
			x, err := s.sheet(t, c, id, true)
			if err != nil {
				return err
			}
			ks, err := cols(t, id)
			if err != nil {
				return err
			}
			data, err := cells(ks, func(k col) string { return c.F(k.Key()) })
			if err != nil {
				return err
			}
			row := Row{"r": c.F("row")}.I("r")
			if row == 0 {
				_, err = t.addRow(x.I("id"), data, "person", true)
				return err
			}
			n, err := t.Run("UPDATE sheet_rows SET data=?,rev=rev+1,updated_at=? WHERE id=? AND sheet_id=? AND rev=?", data, platform.Now(), row, id, c.F("rev"))
			if err == nil && n == 0 {
				err = fail("The row was changed or deleted in the meantime. Nothing was overwritten.")
			}
			return err
		})
		if err != nil {
			return err
		}
		return c.Go(fmt.Sprintf("/app/tables/%d", id), "Saved.")
	})
	a.Member("GET /app/tables/{id}/rows/{row}", "viewer", func(c *ctx) error {
		x, err := s.sheet(db, c, c.ID("id"), true)
		if err != nil {
			return err
		}
		ls, err := rows(db, x.I("id"), " AND id=?", 1, 0, c.ID("row"))
		if err != nil {
			return err
		}
		if len(ls) == 0 {
			return platform.ErrNotFound
		}
		ks, _ := cols(db, x.I("id"))
		return c.Render("row", Row{"Title": x.S("name"), "X": x, "Cols": ks, "L": ls[0]})
	})
	a.Member("POST /app/tables/{id}/pick", "viewer", func(c *ctx) error {
		_ = c.R.ParseForm()
		id, n := c.ID("id"), int64(0)
		err := s.do(c.WSID(), func(t tx) error {
			if _, err := s.sheet(t, c, id, true); err != nil {
				return err
			}
			q := map[string]string{"delete": "DELETE FROM sheet_rows", "show": "UPDATE sheet_rows SET shown=1", "hide": "UPDATE sheet_rows SET shown=0"}[c.F("do")]
			if q == "" {
				return fail("Choose what to do.")
			}
			for _, r := range c.R.Form["row"] {
				k, err := t.Run(q+" WHERE id=? AND sheet_id=?", r, id)
				if err != nil {
					return err
				}
				n += k
			}
			return nil
		})
		if err != nil {
			return err
		}
		return c.Go(fmt.Sprintf("/app/tables/%d", id), fmt.Sprintf("%d rows: done.", n))
	})
	a.Member("POST /app/tables/{id}/columns", "viewer", func(c *ctx) error {
		id := c.ID("id")
		err := s.do(c.WSID(), func(t tx) error {
			if _, err := s.sheet(t, c, id, true); err != nil {
				return err
			}
			n := t.Int("SELECT COUNT(*) FROM sheet_cols WHERE sheet_id=?", id)
			if c.F("do") == "delete" {
				if n < 2 {
					return fail("A table needs at least one column.")
				}
				k, err := t.Run("DELETE FROM sheet_cols WHERE id=? AND sheet_id=?", c.F("col"), id)
				if err == nil && k == 0 {
					err = platform.ErrNotFound
				}
				if err != nil {
					return err
				}
				_, err = t.Exec("UPDATE sheet_rows SET data=json_remove(data,'$.'||json_quote(?)) WHERE sheet_id=?", c.F("col"), id)
				return err
			}
			if n >= maxCols {
				return fail("A table can have 30 columns.")
			}
			return t.addCol(id, int(t.Int("SELECT COALESCE(MAX(pos),0)+1 FROM sheet_cols WHERE sheet_id=?", id)), col{Name: c.F("name"), Kind: c.F("kind"), Choices: choices(c.F("choices")), Required: c.F("required") == "1"})
		})
		if err != nil {
			return err
		}
		return c.Go(fmt.Sprintf("/app/tables/%d", id), "Columns changed.")
	})
	// opening a table to other people needs the editor role, also for a private one
	a.Member("GET /app/tables/{id}/share", "editor", func(c *ctx) error {
		x, err := s.sheet(db, c, c.ID("id"), true)
		if err != nil {
			return err
		}
		ks, _ := cols(db, x.I("id"))
		return c.Render("tableshare", Row{"Title": x.S("name"), "X": x, "Cols": ks, "FormURL": a.Cfg.BaseURL + "/f/" + x.S("form_token"), "ViewURL": a.Cfg.BaseURL + "/t/" + x.S("view_token")})
	})
	a.Member("POST /app/tables/{id}/share", "editor", func(c *ctx) error {
		_ = c.R.ParseForm()
		id := c.ID("id")
		err := s.do(c.WSID(), func(t tx) error {
			x, err := s.sheet(t, c, id, true)
			if err != nil {
				return err
			}
			switch c.F("part") {
			case "form":
				if c.F("form_title") == "" || len(c.R.Form["col"]) == 0 {
					return fail("Give the form a title and choose at least one column.")
				}
				lim, _ := strconv.Atoi(c.F("form_max"))
				if lim < 1 || lim > maxRows {
					return fail("The form can take 1 to 20,000 answers.")
				}
				if _, err = t.Exec("UPDATE sheets SET form_on=?,form_title=?,form_text=?,form_thanks=?,form_max=?,review=?,notify=? WHERE id=?", c.F("form_on") == "1", platform.Trunc(120, c.F("form_title")), platform.Trunc(2000, c.F("form_text")), platform.Trunc(500, c.F("form_thanks")), lim, c.F("review") == "1", c.F("notify") == "1", id); err != nil {
					return err
				}
				return t.flag(id, "in_form", c.R.Form["col"])
			case "view":
				if c.F("view_on") == "1" && len(c.R.Form["col"]) == 0 {
					return fail("Choose the columns that everybody may read.")
				}
				if _, err = t.Exec("UPDATE sheets SET view_on=?,view_text=? WHERE id=?", c.F("view_on") == "1", platform.Trunc(2000, c.F("view_text")), id); err != nil {
					return err
				}
				return t.flag(id, "in_view", c.R.Form["col"])
			case "links":
				_, err = t.Exec("UPDATE sheets SET form_token=?,view_token=? WHERE id=?", platform.Token(16), platform.Token(16), x.I("id"))
				return err
			}
			return platform.ErrNotFound
		})
		if err != nil {
			return err
		}
		c.Audit("table.share", "Table "+c.R.PathValue("id")+": "+c.F("part"))
		return c.Go(fmt.Sprintf("/app/tables/%d/share", id), "Saved.")
	})
	a.Member("POST /app/tables/{id}/delete", "viewer", func(c *ctx) error {
		err := s.do(c.WSID(), func(t tx) error {
			x, err := s.sheet(t, c, c.ID("id"), true)
			if err != nil {
				return err
			}
			if !strings.EqualFold(c.F("name"), x.S("name")) {
				return fail("Type the name of the table to delete it. This cannot be undone.")
			}
			_, err = t.Exec("DELETE FROM sheets WHERE id=?", x.I("id"))
			return err
		})
		if err != nil {
			return err
		}
		return c.Go("/app/tables", "The table is gone.")
	})
	// ---- for everybody ----
	good := " AND EXISTS(SELECT 1 FROM workspaces w WHERE w.id=s.workspace_id AND w.status='active') AND (s.user_id=0 OR EXISTS(SELECT 1 FROM members m JOIN users u ON u.id=m.user_id AND u.status='active' WHERE m.workspace_id=s.workspace_id AND m.user_id=s.user_id))"
	form := func(c *ctx) (Row, []col, error) {
		if !a.Allow("form-get:"+c.IP(), 120, time.Minute) {
			return nil, nil, fail("Too many requests. Please wait a minute.")
		}
		x, err := db.One("SELECT s.* FROM sheets s WHERE form_token=? AND form_on=1"+good, c.R.PathValue("token"))
		if err != nil {
			return nil, nil, err
		}
		if x == nil {
			return nil, nil, platform.ErrNotFound
		}
		ks, err := cols(db, x.I("id"))
		ks = slices.DeleteFunc(ks, func(k col) bool { return !k.InForm })
		c.W.Header().Set("X-Robots-Tag", "noindex, nofollow")
		c.W.Header().Set("Cache-Control", "no-store")
		return x, ks, err
	}
	answers := func(q querier, id int64) int64 {
		return q.Int("SELECT COUNT(*) FROM sheet_rows WHERE sheet_id=? AND source='form'", id)
	}
	a.Public("GET /f/{token}", func(c *ctx) error {
		x, ks, err := form(c)
		if err != nil {
			return err
		}
		return c.Render("form", Row{"Title": x.S("form_title"), "X": x, "Cols": ks, "Vals": map[string]string{}, "Full": answers(db, x.I("id")) >= x.I("form_max"), "Stamp": a.Seal(fmt.Sprintf("%d|%d", x.I("id"), platform.Now()))})
	})
	a.Public("GET /f/{token}/thanks", func(c *ctx) error {
		x, _, err := form(c)
		if err != nil {
			return err
		}
		return c.Render("form", Row{"Title": x.S("form_title"), "X": x, "Done": true})
	})
	a.Public("POST /f/{token}", func(c *ctx) error {
		x, ks, err := form(c)
		if err != nil {
			return err
		}
		id := x.I("id")
		again := func(msg string) error {
			vals := map[string]string{}
			for _, k := range ks {
				vals[k.Key()] = platform.Trunc(maxCell, c.F(k.Key()))
			}
			c.W.WriteHeader(422)
			return c.Render("form", Row{"Title": x.S("form_title"), "X": x, "Cols": ks, "Vals": vals, "Problem": msg, "Stamp": c.F("stamp")})
		}
		thanks := "/f/" + x.S("form_token") + "/thanks"
		if c.F("website") != "" { // the field is invisible, so only programs fill it
			return c.Go(thanks, "")
		}
		of, at, _ := strings.Cut(a.Open(c.F("stamp")), "|")
		age := platform.Now() - Row{"n": at}.I("n")
		if of != x.S("id") || age > 86400 || age < 0 {
			c.R.Form.Set("stamp", a.Seal(fmt.Sprintf("%d|%d", id, platform.Now())))
			return again("The form was open for too long. Please send it again.")
		}
		if age < formPause {
			return again("That was very fast. Please wait a moment and send it again.")
		}
		if !a.Allow(fmt.Sprintf("form:%d:%s", id, c.IP()), 5, 10*time.Minute) || !a.Allow(fmt.Sprintf("form:%d", id), 200, time.Hour) {
			return again("Too many answers in a short time. Please try again later.")
		}
		data, err := cells(ks, func(k col) string { return c.F(k.Key()) })
		if err != nil {
			if isUser(err) {
				return again(err.Error())
			}
			return err
		}
		err = s.do(x.I("workspace_id"), func(t tx) error {
			if answers(t, id) >= x.I("form_max") {
				return fail("This form takes no more answers.")
			}
			_, err := t.addRow(id, data, "form", !x.B("review"))
			return err
		})
		if err != nil {
			if isUser(err) {
				return again(err.Error())
			}
			return err
		}
		if x.B("notify") && a.Allow(fmt.Sprintf("form-note:%d", id), 1, 10*time.Minute) {
			to := x.I("user_id")
			if to == 0 {
				to = x.I("created_by")
			}
			if s.may(db, x.I("workspace_id"), to, "viewer") {
				a.Notify(to, "New answers in "+x.S("name"), "/app/tables/"+x.S("id"))
			}
		}
		return c.Go(thanks, "")
	})
	a.Public("GET /t/{token}", func(c *ctx) error {
		if !a.Allow("form-get:"+c.IP(), 120, time.Minute) {
			return fail("Too many requests. Please wait a minute.")
		}
		x, err := db.One("SELECT s.* FROM sheets s WHERE view_token=? AND view_on=1"+good, c.R.PathValue("token"))
		if err != nil {
			return err
		}
		if x == nil {
			return platform.ErrNotFound
		}
		ks, err := cols(db, x.I("id"))
		if err != nil {
			return err
		}
		ks = slices.DeleteFunc(ks, func(k col) bool { return !k.InView })
		ls, err := rows(db, x.I("id"), " AND shown=1", 500, 0)
		if err != nil {
			return err
		}
		c.W.Header().Set("X-Robots-Tag", "noindex, nofollow")
		c.W.Header().Set("Cache-Control", "no-store")
		return c.Render("tableview", Row{"Title": x.S("name"), "X": x, "Cols": ks, "Rows": ls})
	})
}

func (t tx) flag(sheet int64, name string, ids []string) error {
	if _, err := t.Exec("UPDATE sheet_cols SET "+name+"=0 WHERE sheet_id=?", sheet); err != nil {
		return err
	}
	for _, i := range ids {
		if _, err := t.Exec("UPDATE sheet_cols SET "+name+"=1 WHERE sheet_id=? AND id=?", sheet, i); err != nil {
			return err
		}
	}
	return nil
}

func readCSV(b []byte) ([][]string, error) {
	b = bytes.TrimPrefix(b, []byte("\ufeff"))
	if !isText(b) && len(b) <= maxText || len(b) >= 5<<20 {
		return nil, fail("The file needs to be a CSV file in UTF-8 with less than 5 MB.")
	}
	r := csv.NewReader(bytes.NewReader(b))
	r.FieldsPerRecord, r.LazyQuotes = -1, true
	first, _, _ := bytes.Cut(b, []byte("\n"))
	if bytes.Count(first, []byte(";")) > bytes.Count(first, []byte(",")) {
		r.Comma = ';'
	}
	out := [][]string{}
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fail("The file cannot be read as CSV.")
		}
		if out = append(out, rec); len(out) > maxRows+1 {
			return nil, fail("A table can have 20,000 rows.")
		}
	}
	if len(out) == 0 || len(out[0]) > maxCols {
		return nil, fail("The first line must hold the names of 1 to 30 columns.")
	}
	return out, nil
}

// guess gives number and date columns their kind when every filled cell fits.
func guess(ks []col, ls [][]string) {
	for i := range ks {
		for _, k := range []string{"number", "date", "long"} {
			n, fits := 0, true
			for _, l := range ls {
				if i >= len(l) || strings.TrimSpace(l[i]) == "" {
					continue
				}
				n++
				if k == "long" {
					fits = false
					if len(l[i]) > 200 || strings.Contains(l[i], "\n") {
						fits = true
						break
					}
				} else if _, err := cell(col{Kind: k}, l[i]); err != nil {
					fits = false
					break
				}
			}
			if n > 0 && fits {
				ks[i].Kind = k
				break
			}
		}
	}
}

func (t tx) addLines(sheet int64, ks []col, ls [][]string) error {
	for i, l := range ls {
		at := -1
		data, err := cells(slices.DeleteFunc(slices.Clone(ks), func(k col) bool { return k.ID == 0 }), func(k col) string {
			at = slices.IndexFunc(ks, func(o col) bool { return o.ID == k.ID })
			if at < len(l) {
				return strings.TrimPrefix(l[at], "'")
			}
			return ""
		})
		if err != nil {
			if strings.TrimSpace(strings.Join(l, "")) == "" {
				continue
			}
			return fail("Row %d: %s Nothing was imported.", i+2, err.Error())
		}
		if _, err := t.addRow(sheet, data, "import", true); err != nil {
			return err
		}
	}
	return nil
}

// formulaStart tells whether a spreadsheet could run the text as a formula, also after blanks or with full-width signs.
func formulaStart(s string) bool {
	t := strings.TrimLeft(s, " \t\r\n\u00a0\ufeff\u3000")
	return t != "" && strings.ContainsRune("=+-@＝＋－＠", []rune(t)[0]) || s != "" && strings.ContainsRune("\t\r", rune(s[0]))
}
