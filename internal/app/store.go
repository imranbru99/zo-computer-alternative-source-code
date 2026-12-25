package app

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/imranbru99/zo-computer-alternative-source-code/internal/platform"
)

const (
	maxFile     = 100 << 20 // one file
	maxText     = 1 << 20   // a file that can be edited in the browser
	keepOld     = 20        // versions of one file
	maxTree     = 2000      // files handled in one go: copy, download, publish, unpack
	maxDepth    = 30
	trashDays   = 30
	teamFolder  = "Team"
	maxNameSize = 120
)

// querier is the reading half of a database or a transaction.
type querier interface {
	All(q string, args ...any) ([]Row, error)
	One(q string, args ...any) (Row, error)
	Int(q string, args ...any) int64
}

// tx is a write transaction with the helpers of platform.DB.
type tx struct{ *sql.Tx }

func (t tx) All(q string, args ...any) ([]Row, error) {
	rows, err := t.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []Row{}
	for rows.Next() {
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		r := Row{}
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				r[c] = string(b)
			} else {
				r[c] = vals[i]
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (t tx) One(q string, args ...any) (Row, error) {
	rs, err := t.All(q, args...)
	if err != nil || len(rs) == 0 {
		return nil, err
	}
	return rs[0], nil
}

func (t tx) Int(q string, args ...any) int64 {
	var n sql.NullFloat64
	if t.QueryRow(q, args...).Scan(&n) != nil {
		return 0
	}
	return int64(n.Float64)
}

func (t tx) Run(q string, args ...any) (int64, error) {
	r, err := t.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

func (t tx) Insert(table string, r Row) (int64, error) {
	cols, marks, args := []string{}, []string{}, []any{}
	for k, v := range r {
		cols, marks, args = append(cols, k), append(marks, "?"), append(args, v)
	}
	res, err := t.Exec("INSERT INTO "+table+"("+strings.Join(cols, ",")+") VALUES("+strings.Join(marks, ",")+")", args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// do runs fn in one write transaction and then removes contents that nothing refers to any more.
func (s *service) do(ws int64, fn func(t tx) error) error {
	raw, err := s.a.DB.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	defer func() { _ = raw.Rollback() }()
	t := tx{raw}
	if err := fn(t); err != nil {
		return err
	}
	gone, err := t.All("DELETE FROM blobs WHERE workspace_id=? AND NOT EXISTS(SELECT 1 FROM versions v WHERE v.blob=blobs.name) AND NOT EXISTS(SELECT 1 FROM site_files f WHERE f.blob=blobs.name) RETURNING name", ws)
	if err != nil {
		return err
	}
	if err := raw.Commit(); err != nil {
		return err
	}
	for _, b := range gone {
		_ = s.disk.Remove(blobPath(b.S("name")))
	}
	return nil
}

// ---- contents on disk ----
//
// The names that people choose live in the database only. On disk every content has a random name,
// so there is no path to escape from, no link to follow and no special file to open.

func blobPath(name string) string { return "blobs/" + name[:2] + "/" + name }

func newBlob() string {
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// store writes a content of at most limit bytes and returns its name and size.
func (s *service) store(r io.Reader, limit int64) (string, int64, error) {
	name := newBlob()
	if err := s.disk.MkdirAll("blobs/"+name[:2], 0o700); err != nil {
		return "", 0, err
	}
	f, err := s.disk.OpenFile(blobPath(name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", 0, err
	}
	n, err := io.Copy(f, io.LimitReader(r, limit+1))
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil && n > limit {
		err = platform.UserError("The file is larger than " + size(limit) + ".")
	}
	if err != nil {
		_ = s.disk.Remove(blobPath(name))
		return "", 0, err
	}
	return name, n, nil
}

func (s *service) open(blob string) (*os.File, error) {
	if len(blob) != 40 {
		return nil, fs.ErrNotExist
	}
	return s.disk.Open(blobPath(blob))
}

func (s *service) read(blob string, limit int64) ([]byte, error) {
	f, err := s.open(blob)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit))
}

// tidy removes unfinished uploads, old trash and contents that a crash left behind.
func (s *service) tidy(context.Context) {
	db, now := s.a.DB, platform.Now()
	ups, _ := db.All("DELETE FROM uploads WHERE created_at<? RETURNING token", now-86400)
	for _, u := range ups {
		_ = s.disk.Remove("uploads/" + u.S("token"))
	}
	old, _ := db.All("SELECT DISTINCT workspace_id FROM nodes WHERE trashed_at>0 AND trashed_at<?", now-trashDays*86400)
	for _, w := range old {
		if err := s.do(w.I("workspace_id"), func(t tx) error {
			return t.forget("workspace_id=? AND trashed_at>0 AND trashed_at<?", w.I("workspace_id"), now-trashDays*86400)
		}); err != nil {
			slog.Error("trash", "err", err)
		}
	}
	_ = fs.WalkDir(s.disk.FS(), "blobs", func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return nil
		}
		if i, err := e.Info(); err == nil && time.Since(i.ModTime()) > time.Hour && db.Int("SELECT COUNT(*) FROM blobs WHERE name=?", e.Name()) == 0 {
			_ = s.disk.Remove(p)
		}
		return nil
	})
}

// ---- names and kinds ----

func size(n int64) string {
	switch {
	case n < 1000:
		return strconv.FormatInt(n, 10) + " bytes"
	case n < 1<<20:
		return strconv.FormatInt(max(1, n>>10), 10) + " KB"
	case n < 1<<30:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/(1<<20)), ".0") + " MB"
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
}

// cleanName checks one file or folder name.
func cleanName(n string) (string, error) {
	n = strings.TrimSpace(n)
	if n == "" || n == "." || n == ".." || utf8.RuneCountInString(n) > maxNameSize || !utf8.ValidString(n) {
		return "", platform.UserError("Give a name of 1 to 120 characters.")
	}
	for _, r := range n {
		if r == '/' || r == '\\' || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError {
			return "", platform.UserError("A name cannot contain slashes or invisible characters.")
		}
	}
	return n, nil
}

// split cuts a path into checked names. The empty path is the top.
func split(p string) ([]string, error) {
	out := []string{}
	for _, n := range strings.Split(strings.Trim(strings.TrimSpace(p), "/"), "/") {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}
		c, err := cleanName(n)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if len(out) > maxDepth {
		return nil, platform.UserError("Folders can be nested 30 deep.")
	}
	return out, nil
}

func ext(name string) string { return strings.ToLower(strings.TrimPrefix(path.Ext(name), ".")) }

var kinds = map[string]string{
	"md": "text", "txt": "text", "csv": "sheet", "tsv": "sheet", "json": "code", "xml": "code", "yml": "code", "yaml": "code", "toml": "code", "html": "web", "htm": "web", "css": "code", "js": "code", "mjs": "code", "log": "text", "ics": "text", "svg": "drawing",
	"png": "image", "jpg": "image", "jpeg": "image", "gif": "image", "webp": "image", "pdf": "paper", "doc": "paper", "docx": "paper", "odt": "paper", "xls": "sheet", "xlsx": "sheet", "ods": "sheet", "zip": "pack", "gz": "pack", "tar": "pack", "mp3": "sound", "ogg": "sound", "wav": "sound", "m4a": "sound", "mp4": "film", "webm": "film", "mov": "film",
}

func kind(name string) string {
	if k := kinds[ext(name)]; k != "" {
		return k
	}
	return "other"
}

var types = map[string]string{"md": "text/markdown", "txt": "text/plain", "csv": "text/csv", "json": "application/json", "html": "text/html", "htm": "text/html", "css": "text/css", "js": "text/javascript", "mjs": "text/javascript", "svg": "image/svg+xml", "png": "image/png", "jpg": "image/jpeg", "jpeg": "image/jpeg", "gif": "image/gif", "webp": "image/webp", "pdf": "application/pdf", "mp3": "audio/mpeg", "ogg": "audio/ogg", "wav": "audio/wav", "m4a": "audio/mp4", "mp4": "video/mp4", "webm": "video/webm", "woff2": "font/woff2", "woff": "font/woff", "ico": "image/x-icon", "xml": "application/xml", "webmanifest": "application/manifest+json", "txt.map": "application/json", "wasm": "application/wasm"}

func mimeOf(name string) string {
	if t := types[ext(name)]; t != "" {
		return t
	}
	return "application/octet-stream"
}

// picture returns the type of a bitmap when name and content agree, and nothing otherwise.
func picture(name string, head []byte) string {
	t := mimeOf(name)
	if kind(name) == "image" && http.DetectContentType(head) == t {
		return t
	}
	return ""
}

func isText(b []byte) bool {
	return len(b) <= maxText && utf8.Valid(b) && !strings.ContainsRune(string(b), 0)
}

func attachment(name string) string {
	return mime.FormatMediaType("attachment", map[string]string{"filename": name})
}

// ---- the tree ----

// space is the private shelf of one person, or the shelf of the team when user is 0.
type space struct{ ws, user int64 }

func (sp space) prefix() string {
	if sp.user == 0 {
		return teamFolder + "/"
	}
	return ""
}

const live = " AND trashed_at=0"

func child(q querier, sp space, parent int64, name string) (Row, error) {
	return q.One("SELECT * FROM nodes WHERE workspace_id=? AND user_id=? AND parent_id=? AND lname=?"+live, sp.ws, sp.user, parent, strings.ToLower(name))
}

// find walks a path. A nil row with no error means that nothing is there.
func find(q querier, sp space, p string) (Row, error) {
	ns, err := split(p)
	if err != nil {
		return nil, err
	}
	var n Row
	for i, name := range ns {
		if n, err = child(q, sp, n.I("id"), name); err != nil || n == nil {
			return nil, err
		}
		if i < len(ns)-1 && !n.B("dir") {
			return nil, nil
		}
	}
	return n, nil
}

// pathOf returns the path of a node inside its space.
func pathOf(q querier, n Row) string {
	p := n.S("name")
	for i := 0; n.I("parent_id") > 0 && i < maxDepth*2; i++ {
		var err error
		if n, err = q.One("SELECT * FROM nodes WHERE id=?", n.I("parent_id")); err != nil || n == nil {
			break
		}
		p = n.S("name") + "/" + p
	}
	return p
}

func depth(q querier, id int64) int {
	d := 0
	for id > 0 && d < maxDepth*2 {
		id = q.Int("SELECT parent_id FROM nodes WHERE id=?", id)
		d++
	}
	return d
}

// under lists a folder with everything in it, folders before their contents. The path column is relative.
func under(q querier, id int64, limit int) ([]Row, error) {
	return q.All(`WITH RECURSIVE t(id,path,d) AS (SELECT id,'',0 FROM nodes WHERE id=?1 UNION ALL SELECT n.id, CASE WHEN t.path='' THEN n.name ELSE t.path||'/'||n.name END, t.d+1 FROM nodes n JOIN t ON n.parent_id=t.id WHERE n.trashed_at=0 AND t.d<70)
SELECT n.*,t.path,t.d,(SELECT blob FROM versions v WHERE v.node_id=n.id AND v.ver=n.ver) AS blob FROM t JOIN nodes n ON n.id=t.id ORDER BY t.d,t.path LIMIT ?2`, id, limit)
}

func (t tx) mkdir(sp space, by, parent int64, name string) (Row, error) {
	name, err := cleanName(name)
	if err != nil {
		return nil, err
	}
	if sp.user > 0 && parent == 0 && strings.EqualFold(name, teamFolder) {
		return nil, platform.UserError("“Team” is the name of the shared shelf. Choose another name.")
	}
	n, err := child(t, sp, parent, name)
	if err != nil {
		return nil, err
	}
	if n != nil {
		if n.B("dir") {
			return n, nil
		}
		return nil, platform.UserError("A file with the name " + name + " is already there.")
	}
	if depth(t, parent) >= maxDepth {
		return nil, platform.UserError("Folders can be nested 30 deep.")
	}
	now := platform.Now()
	r := Row{"workspace_id": sp.ws, "user_id": sp.user, "parent_id": parent, "name": name, "lname": strings.ToLower(name), "dir": 1, "created_by": by, "created_at": now, "updated_at": now}
	id, err := t.Insert("nodes", r)
	if err != nil {
		return nil, err
	}
	r["id"] = id
	_, err = t.Exec("INSERT INTO nodes_fts(rowid,name,body) VALUES(?,?,'')", id, name)
	return r, err
}

// mkdirs makes sure that a folder path exists and returns its id. The top is 0.
func (t tx) mkdirs(sp space, by int64, names []string) (int64, error) {
	id := int64(0)
	for _, n := range names {
		r, err := t.mkdir(sp, by, id, n)
		if err != nil {
			return 0, err
		}
		id = r.I("id")
	}
	return id, nil
}

// errOld says that somebody else saved the file in the meantime.
var errOld = platform.UserError("The file was changed in the meantime. Nothing was overwritten.")

// put saves a stored content as a new file or as the next version of an existing one.
// base is the version the change starts from, or -1 to accept any.
func (s *service) put(t tx, sp space, by, parent int64, name, blob string, n, base int64, note string) (Row, error) {
	name, err := cleanName(name)
	if err != nil {
		return nil, err
	}
	if sp.user > 0 && parent == 0 && strings.EqualFold(name, teamFolder) {
		return nil, platform.UserError("“Team” is the name of the shared shelf. Choose another name.")
	}
	old, err := child(t, sp, parent, name)
	if err != nil {
		return nil, err
	}
	if old != nil && old.B("dir") {
		return nil, platform.UserError("A folder with the name " + name + " is already there.")
	}
	if base >= 0 && old.I("ver") != base {
		return nil, errOld
	}
	now := platform.Now()
	if t.Int("SELECT COUNT(*) FROM blobs WHERE name=? AND workspace_id=?", blob, sp.ws) == 0 {
		if err := s.room(t, sp.ws, n); err != nil {
			return nil, err
		}
		if _, err := t.Exec("INSERT INTO blobs(name,workspace_id,size,created_at) VALUES(?,?,?,?)", blob, sp.ws, n, now); err != nil {
			return nil, err
		}
	}
	body, text := "", 0
	if n <= maxText {
		b, err := s.read(blob, maxText)
		if err != nil {
			return nil, err
		}
		if isText(b) {
			body, text = string(b[:min(len(b), 200<<10)]), 1
		}
	}
	id, ver := old.I("id"), old.I("ver")+1
	if old == nil {
		id, err = t.Insert("nodes", Row{"workspace_id": sp.ws, "user_id": sp.user, "parent_id": parent, "name": name, "lname": strings.ToLower(name), "size": n, "text": text, "ver": ver, "created_by": by, "created_at": now, "updated_at": now})
	} else {
		_, err = t.Exec("UPDATE nodes SET size=?,text=?,ver=?,updated_at=? WHERE id=?", n, text, ver, now, id)
	}
	if err != nil {
		return nil, err
	}
	if _, err := t.Insert("versions", Row{"node_id": id, "ver": ver, "blob": blob, "size": n, "by_user": by, "note": note, "created_at": now}); err != nil {
		return nil, err
	}
	if _, err := t.Exec("DELETE FROM versions WHERE node_id=? AND ver<=?", id, ver-keepOld); err != nil {
		return nil, err
	}
	if _, err := t.Exec("DELETE FROM nodes_fts WHERE rowid=?", id); err != nil {
		return nil, err
	}
	if _, err := t.Exec("INSERT INTO nodes_fts(rowid,name,body) VALUES(?,?,?)", id, name, strings.ToValidUTF8(body, "")); err != nil {
		return nil, err
	}
	return t.One("SELECT * FROM nodes WHERE id=?", id)
}

// room fails when n more bytes do not fit into the plan. It runs inside the transaction that adds them.
func (s *service) room(t tx, ws, n int64) error {
	w, err := t.One("SELECT * FROM workspaces WHERE id=?", ws)
	if err != nil {
		return err
	}
	lim, ok := s.a.PlanOf(w).Limits["storage"]
	if ok && lim >= 0 && t.Int("SELECT (SELECT COALESCE(SUM(size),0) FROM blobs WHERE workspace_id=?1)+(SELECT COALESCE(SUM(size),0) FROM uploads WHERE workspace_id=?1)", ws)+n > lim<<20 {
		return platform.UserError("There is no room for this file. Your plan includes " + size(lim<<20) + ", old versions and the trash included.")
	}
	return nil
}

func (s *service) used(ws int64) (used, limit int64) {
	w, _ := s.a.DB.One("SELECT * FROM workspaces WHERE id=?", ws)
	limit = s.a.PlanOf(w).Limits["storage"]
	if limit > 0 {
		limit <<= 20
	}
	return s.a.DB.Int("SELECT COALESCE(SUM(size),0) FROM blobs WHERE workspace_id=?", ws), limit
}

// save stores bytes and puts them at a path. Missing folders are created.
func (s *service) save(sp space, by int64, p string, b []byte, base int64, note string) (Row, error) {
	ns, err := split(p)
	if err != nil {
		return nil, err
	}
	if len(ns) == 0 {
		return nil, platform.UserError("Give the file a name.")
	}
	blob, n, err := s.store(strings.NewReader(string(b)), maxFile)
	if err != nil {
		return nil, err
	}
	var r Row
	err = s.do(sp.ws, func(t tx) error {
		dir, err := t.mkdirs(sp, by, ns[:len(ns)-1])
		if err != nil {
			return err
		}
		r, err = s.put(t, sp, by, dir, ns[len(ns)-1], blob, n, base, note)
		return err
	})
	if err != nil {
		_ = s.disk.Remove(blobPath(blob))
	}
	return r, err
}

// move gives a node a new place and name, also in another space.
func (t tx) move(n Row, to space, parent int64, name string) error {
	name, err := cleanName(name)
	if err != nil {
		return err
	}
	if to.user > 0 && parent == 0 && strings.EqualFold(name, teamFolder) {
		return platform.UserError("“Team” is the name of the shared shelf. Choose another name.")
	}
	if parent > 0 {
		for up, i := parent, 0; up > 0 && i < maxDepth*2; i++ {
			if up == n.I("id") {
				return platform.UserError("A folder cannot be moved into itself.")
			}
			up = t.Int("SELECT parent_id FROM nodes WHERE id=?", up)
		}
	}
	if o, err := child(t, to, parent, name); err != nil {
		return err
	} else if o != nil && o.I("id") != n.I("id") {
		return platform.UserError(name + " is already there. Nothing was overwritten.")
	}
	all, err := under(t, n.I("id"), 100000)
	if err != nil {
		return err
	}
	if deep := depth(t, parent); len(all) > 0 && deep+int(all[len(all)-1].I("d")) >= maxDepth {
		return platform.UserError("Folders can be nested 30 deep.")
	}
	if to.user != n.I("user_id") {
		if t.Int("SELECT COUNT(*) FROM sites WHERE state<>'deleted' AND folder_id IN (WITH RECURSIVE t(id) AS (SELECT ? UNION ALL SELECT n.id FROM nodes n JOIN t ON n.parent_id=t.id) SELECT id FROM t)", n.I("id")) > 0 {
			return platform.UserError("A site is made from this folder, so it stays on its shelf. Delete the site first.")
		}
		for _, x := range all {
			if _, err := t.Exec("UPDATE nodes SET user_id=? WHERE id=?", to.user, x.I("id")); err != nil {
				return err
			}
		}
	}
	if _, err := t.Exec("UPDATE nodes SET parent_id=?,name=?,lname=?,updated_at=? WHERE id=?", parent, name, strings.ToLower(name), platform.Now(), n.I("id")); err != nil {
		return err
	}
	_, err = t.Exec("UPDATE nodes_fts SET name=? WHERE rowid=?", name, n.I("id"))
	return err
}

// copy duplicates a file or a folder. Copies share their contents on disk until one of them changes.
func (s *service) copy(t tx, n Row, to space, by, parent int64, name string) (Row, error) {
	name, err := cleanName(name)
	if err != nil {
		return nil, err
	}
	all, err := under(t, n.I("id"), maxTree+1)
	if err != nil {
		return nil, err
	}
	if len(all) > maxTree {
		return nil, platform.UserError("The folder has more than 2,000 files. Copy it in parts.")
	}
	if o, err := child(t, to, parent, name); err != nil {
		return nil, err
	} else if o != nil {
		return nil, platform.UserError(name + " is already there. Nothing was overwritten.")
	}
	ids, first := map[int64]int64{}, Row(nil)
	for _, x := range all {
		p, nm := ids[x.I("parent_id")], x.S("name")
		if first == nil {
			p, nm = parent, name
		}
		var r Row
		if x.B("dir") {
			r, err = t.mkdir(to, by, p, nm)
		} else {
			r, err = s.put(t, to, by, p, nm, x.S("blob"), x.I("size"), 0, "Copy")
		}
		if err != nil {
			return nil, err
		}
		ids[x.I("id")] = r.I("id")
		if first == nil {
			first = r
		}
	}
	return first, nil
}

// drop removes contents of a change that did not happen.
func (s *service) drop(blobs []string) {
	for _, b := range blobs {
		_ = s.disk.Remove(blobPath(b))
	}
}

// trash moves a node and its contents to the trash.
func (t tx) trash(n Row) error {
	all, err := under(t, n.I("id"), 100000)
	if err != nil {
		return err
	}
	now := platform.Now()
	for _, x := range all {
		if _, err := t.Exec("UPDATE nodes SET trashed_at=?,trash_root=? WHERE id=?", now, n.I("id"), x.I("id")); err != nil {
			return err
		}
	}
	return nil
}

// restore takes a node out of the trash. If its folder is gone it returns to the top; if its name is taken it gets a new one.
func (t tx) restore(n Row) (string, error) {
	sp, parent, name := space{n.I("workspace_id"), n.I("user_id")}, n.I("parent_id"), n.S("name")
	if parent > 0 && t.Int("SELECT COUNT(*) FROM nodes WHERE id=? AND dir=1 AND user_id=?"+live, parent, sp.user) == 0 {
		parent = 0
	}
	e := path.Ext(name)
	if n.B("dir") {
		e = ""
	}
	for i := 1; ; i++ {
		o, err := child(t, sp, parent, name)
		if err != nil {
			return "", err
		}
		if o == nil {
			break
		}
		if name = strings.TrimSuffix(n.S("name"), e) + " (restored " + strconv.Itoa(i) + ")" + e; i > 200 {
			return "", platform.UserError("The name is taken.")
		}
	}
	if _, err := t.Exec("UPDATE nodes SET parent_id=?,name=?,lname=? WHERE id=?", parent, name, strings.ToLower(name), n.I("id")); err != nil {
		return "", err
	}
	_, err := t.Exec("UPDATE nodes SET trashed_at=0,trash_root=0 WHERE trash_root=? AND workspace_id=?", n.I("id"), sp.ws)
	return name, err
}

// forget deletes nodes for good. where comes from code.
func (t tx) forget(where string, args ...any) error {
	if _, err := t.Exec("DELETE FROM nodes_fts WHERE rowid IN(SELECT id FROM nodes WHERE "+where+")", args...); err != nil {
		return err
	}
	_, err := t.Exec("DELETE FROM nodes WHERE "+where, args...)
	return err
}

func isUser(err error) bool { var u platform.UserError; return errors.As(err, &u) }
