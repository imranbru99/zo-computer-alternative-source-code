package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/imranbru99/zo-computer-alternative-source-code/internal/agent"
	"github.com/imranbru99/zo-computer-alternative-source-code/internal/platform"
)

type (
	// Row is a database record.
	Row = platform.Row
	ctx = platform.Ctx
)

func fail(format string, args ...any) error {
	return platform.UserError(fmt.Sprintf(format, args...))
}

// user_id 0 marks what belongs to the team. Everything else belongs to one person.
const schema = `
CREATE TABLE IF NOT EXISTS nodes(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, user_id INTEGER NOT NULL, parent_id INTEGER NOT NULL DEFAULT 0, name TEXT NOT NULL, lname TEXT NOT NULL, dir INTEGER NOT NULL DEFAULT 0, size INTEGER NOT NULL DEFAULT 0, text INTEGER NOT NULL DEFAULT 0, ver INTEGER NOT NULL DEFAULT 0, created_by INTEGER NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, trashed_at INTEGER NOT NULL DEFAULT 0, trash_root INTEGER NOT NULL DEFAULT 0);
CREATE UNIQUE INDEX IF NOT EXISTS ix_nodes_name ON nodes(workspace_id,user_id,parent_id,lname) WHERE trashed_at=0;
CREATE INDEX IF NOT EXISTS ix_nodes_parent ON nodes(parent_id);
CREATE INDEX IF NOT EXISTS ix_nodes_trash ON nodes(trash_root);
CREATE TABLE IF NOT EXISTS versions(id INTEGER PRIMARY KEY AUTOINCREMENT, node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE, ver INTEGER NOT NULL, blob TEXT NOT NULL, size INTEGER NOT NULL, by_user INTEGER NOT NULL, note TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, UNIQUE(node_id,ver));
CREATE INDEX IF NOT EXISTS ix_versions_blob ON versions(blob);
CREATE TABLE IF NOT EXISTS blobs(name TEXT PRIMARY KEY, workspace_id INTEGER NOT NULL, size INTEGER NOT NULL, created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS ix_blobs ON blobs(workspace_id);
CREATE VIRTUAL TABLE IF NOT EXISTS nodes_fts USING fts5(name, body, tokenize='unicode61 remove_diacritics 2');
INSERT INTO nodes_fts(nodes_fts,rank) VALUES('secure-delete',1);
CREATE TABLE IF NOT EXISTS uploads(token TEXT PRIMARY KEY, workspace_id INTEGER NOT NULL, user_id INTEGER NOT NULL, space INTEGER NOT NULL, parent_id INTEGER NOT NULL, name TEXT NOT NULL, size INTEGER NOT NULL, got INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS sites(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, user_id INTEGER NOT NULL, folder_id INTEGER NOT NULL, title TEXT NOT NULL, slug TEXT NOT NULL UNIQUE, key TEXT NOT NULL UNIQUE, access TEXT NOT NULL DEFAULT 'link', state TEXT NOT NULL DEFAULT 'draft', release_id INTEGER NOT NULL DEFAULT 0, blocked TEXT NOT NULL DEFAULT '', created_by INTEGER NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS releases(id INTEGER PRIMARY KEY AUTOINCREMENT, site_id INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE, n INTEGER NOT NULL, plain INTEGER NOT NULL DEFAULT 0, files INTEGER NOT NULL, size INTEGER NOT NULL, note TEXT NOT NULL DEFAULT '', by_user INTEGER NOT NULL, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS site_files(release_id INTEGER NOT NULL REFERENCES releases(id) ON DELETE CASCADE, path TEXT NOT NULL, blob TEXT NOT NULL, size INTEGER NOT NULL, PRIMARY KEY(release_id,path));
CREATE INDEX IF NOT EXISTS ix_site_blob ON site_files(blob);
CREATE TABLE IF NOT EXISTS visits(site_id INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE, day TEXT NOT NULL, path TEXT NOT NULL, n INTEGER NOT NULL, PRIMARY KEY(site_id,day,path));
CREATE TABLE IF NOT EXISTS passes(hash TEXT PRIMARY KEY, site_id INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE, user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE, draft INTEGER NOT NULL, expires_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS sheets(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, user_id INTEGER NOT NULL, name TEXT NOT NULL, lname TEXT NOT NULL, form_token TEXT NOT NULL UNIQUE, form_on INTEGER NOT NULL DEFAULT 0, form_title TEXT NOT NULL DEFAULT '', form_text TEXT NOT NULL DEFAULT '', form_thanks TEXT NOT NULL DEFAULT '', form_max INTEGER NOT NULL DEFAULT 500, view_token TEXT NOT NULL UNIQUE, view_on INTEGER NOT NULL DEFAULT 0, view_text TEXT NOT NULL DEFAULT '', review INTEGER NOT NULL DEFAULT 1, notify INTEGER NOT NULL DEFAULT 1, created_by INTEGER NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, UNIQUE(workspace_id,user_id,lname));
CREATE TABLE IF NOT EXISTS sheet_cols(id INTEGER PRIMARY KEY AUTOINCREMENT, sheet_id INTEGER NOT NULL REFERENCES sheets(id) ON DELETE CASCADE, pos INTEGER NOT NULL, name TEXT NOT NULL, kind TEXT NOT NULL DEFAULT 'text', choices TEXT NOT NULL DEFAULT '', required INTEGER NOT NULL DEFAULT 0, in_form INTEGER NOT NULL DEFAULT 1, in_view INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS ix_cols ON sheet_cols(sheet_id,pos);
CREATE TABLE IF NOT EXISTS sheet_rows(id INTEGER PRIMARY KEY AUTOINCREMENT, sheet_id INTEGER NOT NULL REFERENCES sheets(id) ON DELETE CASCADE, data TEXT NOT NULL, source TEXT NOT NULL DEFAULT 'person', shown INTEGER NOT NULL DEFAULT 1, rev INTEGER NOT NULL DEFAULT 1, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS ix_rows ON sheet_rows(sheet_id,id);
CREATE TABLE IF NOT EXISTS jobs(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE, name TEXT NOT NULL, steps TEXT NOT NULL DEFAULT '[]', every TEXT NOT NULL DEFAULT 'hand', weekday INTEGER NOT NULL DEFAULT 1, at TEXT NOT NULL DEFAULT '08:00', active INTEGER NOT NULL DEFAULT 0, fails INTEGER NOT NULL DEFAULT 0, next_at INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS job_runs(id INTEGER PRIMARY KEY AUTOINCREMENT, job_id INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE, try INTEGER NOT NULL DEFAULT 0, state TEXT NOT NULL, log TEXT NOT NULL DEFAULT '[]', created_at INTEGER NOT NULL, done_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS ix_job_runs ON job_runs(state,id);
CREATE TABLE IF NOT EXISTS talk(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE, role TEXT NOT NULL, body TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'done', engine TEXT NOT NULL DEFAULT '', plan TEXT NOT NULL DEFAULT '', plan_state TEXT NOT NULL DEFAULT '', undo TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS ix_talk ON talk(workspace_id,user_id,id);
`

type service struct {
	a    *platform.App
	disk *os.Root
	busy sync.Map // uploads and conversations that are being worked on
	site host
}

// host describes where the sites of people are served.
type host struct {
	scheme, name, port string
	many               bool // every site has a host name of its own
	sandbox            bool // pages get no origin of their own
	near               bool // shares a registrable domain with the panel
}

func (h host) set() bool { return h.name != "" }

func hostname(h string) string {
	if i := strings.LastIndex(h, ":"); i > strings.LastIndex(h, "]") {
		h = h[:i]
	}
	return strings.ToLower(strings.TrimSuffix(h, "."))
}

// parseHost checks SITE_URL against the address of the panel.
func parseHost(raw, panel string) (host, error) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return host{}, nil
	}
	star := strings.Contains(raw, "://*.")
	u, err := url.Parse(strings.Replace(raw, "://*.", "://", 1))
	p, perr := url.Parse(panel)
	if err != nil || perr != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.User != nil || strings.Contains(u.Host, "*") {
		return host{}, fmt.Errorf("SITE_URL must look like https://*.pages.example.net or https://pages.example.net")
	}
	h := host{scheme: u.Scheme, name: hostname(u.Host), port: u.Port(), many: star}
	ph := hostname(p.Host)
	if h.name == ph || star && strings.HasSuffix(ph, "."+h.name) {
		return host{}, fmt.Errorf("SITE_URL must use another host name than BASE_URL (%s). A different port is not enough, because cookies ignore ports", ph)
	}
	a, e1 := publicsuffix.EffectiveTLDPlusOne(h.name)
	b, e2 := publicsuffix.EffectiveTLDPlusOne(ph)
	h.near = e1 == nil && e2 == nil && a == b || strings.HasSuffix(h.name, "."+ph) && ph != "localhost"
	h.sandbox = !star || h.near
	return h, nil
}

// match reports whether a request is for the site host, and the label in front of it.
func (h host) match(r *http.Request) (label string, ok bool) {
	if !h.set() {
		return "", false
	}
	n := hostname(r.Host)
	if n == h.name {
		return "", true
	}
	if h.many && strings.HasSuffix(n, "."+h.name) {
		return strings.TrimSuffix(n, "."+h.name), true
	}
	return "", false
}

// address returns the address of a site by its label.
func (h host) address(label string) string {
	port := ""
	if h.port != "" {
		port = ":" + h.port
	}
	if h.many {
		return h.scheme + "://" + label + "." + h.name + port + "/"
	}
	return h.scheme + "://" + h.name + port + "/" + label + "/"
}

// Setup registers modules, pages and background work and returns the handler of the whole server.
func Setup(bg context.Context, a *platform.App) (http.Handler, error) {
	raw := os.Getenv("SITE_URL")
	if raw == "" && a.Cfg.Demo {
		if i := strings.LastIndex(a.Cfg.Addr, ":"); i >= 0 && !strings.Contains(a.Cfg.BaseURL, "localhost") {
			raw = "http://*.localhost" + a.Cfg.Addr[i:]
		}
	}
	h, err := parseHost(raw, a.Cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	s, err := newService(a, h)
	if err != nil {
		return nil, err
	}
	switch {
	case !h.set():
		slog.Info("SITE_URL is not set: sites are published as plain pages without scripts and styles")
	case h.near:
		slog.Warn("SITE_URL shares a domain with BASE_URL: pages of sites run in a sandbox. Use a separate domain to lift it")
	}
	_, _ = a.DB.Run("UPDATE job_runs SET state='failed',done_at=?,log=? WHERE state='running'", platform.Now(), `[{"title":"Stopped","text":"The server was restarted during this run.","bad":true}]`)
	_, _ = a.DB.Run("UPDATE talk SET state='done',body='The server was restarted before the answer was ready. Please ask again.' WHERE state='working'")
	// Separate loops, so that one slow job does not hold up the others.
	for range 4 {
		a.Every(bg, 700*time.Millisecond, s.runNext)
	}
	a.Every(bg, 5*time.Second, s.schedule)
	a.Every(bg, time.Hour, s.tidy)
	go s.tidy(bg)
	return s.front(a.Handler()), nil
}

func newService(a *platform.App, h host) (*service, error) {
	s := &service{a: a, site: h}
	for _, m := range s.modules() {
		if err := a.AddResource(m); err != nil {
			return nil, err
		}
	}
	if _, err := a.DB.Exec(schema); err != nil {
		return nil, err
	}
	d, err := os.OpenRoot(a.Cfg.DataDir)
	if err != nil {
		return nil, err
	}
	s.disk = d
	for _, p := range []string{"blobs", "uploads"} {
		if err := d.MkdirAll(p, 0o700); err != nil {
			return nil, err
		}
	}
	booted = s
	s.fileRoutes()
	s.uploadRoutes()
	s.siteRoutes()
	s.sheetRoutes()
	s.jobRoutes()
	s.askRoutes()
	s.apiRoutes()
	a.Dashboard = s.shelf
	a.Starter = s.starter
	return s, nil
}

func (s *service) modules() []*platform.Resource {
	return []*platform.Resource{
		{Key: "snippets", Title: "Templates", Singular: "template", Order: "name", Desc: "Texts for jobs, shared by the workspace. {{date}}, {{page}}, {{table}} and {{#rows}}…{{/rows}} are filled in when a job runs.", Fields: []platform.Field{
			{Name: "name", Label: "Name", Type: "text", Required: true, List: true},
			{Name: "about", Label: "What it is for", Type: "text", List: true},
			{Name: "body", Label: "Text", Type: "textarea", Required: true, Help: "{{date}}, {{time}}, {{weekday}}, {{page}}, {{page.rates.EUR}}, {{count}}, {{table}}, {{#rows}}- {{Column name}}{{/rows}}"},
		}, Check: func(_ *ctx, r Row) error { return checkTemplate(r.S("body")) }},
		{Key: "addresses", Title: "Addresses", Singular: "address", Order: "name", Write: "manager", Desc: "Web addresses that jobs may read with a key. The key is stored encrypted and is sent only to this address.", Fields: []platform.Field{
			{Name: "name", Label: "Name", Type: "text", Required: true, List: true},
			{Name: "url", Label: "Address", Type: "url", Required: true, List: true, Min: "editor"},
			{Name: "auth", Label: "Authorization header", Type: "secret", Help: "Optional, for example: Bearer 1234"},
		}},
	}
}

func (s *service) zone(uid int64) *time.Location {
	u, _ := s.a.DB.One("SELECT timezone FROM users WHERE id=?", uid)
	if l, err := time.LoadLocation(u.S("timezone")); err == nil {
		return l
	}
	return time.UTC
}

func (s *service) model(ws Row, tokens int64) agent.Model {
	t := .2
	if ws.S("llm_base") != "" && ws.S("llm_model") != "" {
		return agent.Model{Base: ws.S("llm_base"), Name: ws.S("llm_model"), Key: s.a.Open(ws.S("llm_key")), AllowPrivate: s.a.Cfg.AllowPrivateNet, Temperature: &t, MaxTokens: tokens}
	}
	return agent.Model{Base: s.a.Cfg.LLMBase, Name: s.a.Cfg.LLMModel, Key: s.a.Cfg.LLMKey, AllowPrivate: true, Temperature: &t, MaxTokens: tokens}
}

// may reports whether a person is still an active member with at least the given role.
func (s *service) may(q querier, ws, uid int64, min string) bool {
	m, _ := q.One("SELECT m.role FROM members m JOIN users u ON u.id=m.user_id AND u.status='active' JOIN workspaces w ON w.id=m.workspace_id AND w.status='active' WHERE m.workspace_id=? AND m.user_id=?", ws, uid)
	return m != nil && (&ctx{Role: m.S("role")}).Can(min)
}

// shelf is the first page after signing in.
func (s *service) shelf(c *ctx) (string, Row, error) {
	db := s.a.DB
	files, err := db.All("SELECT * FROM nodes WHERE workspace_id=? AND user_id IN(0,?) AND dir=0"+live+" ORDER BY updated_at DESC,id DESC LIMIT 6", c.WSID(), c.UID())
	if err != nil {
		return "", nil, err
	}
	for _, f := range files {
		f["Kind"], f["Size"] = kind(f.S("name")), size(f.I("size"))
	}
	sites, _ := db.All("SELECT s.*,(SELECT COALESCE(SUM(n),0) FROM visits v WHERE v.site_id=s.id AND v.day>=?) AS seen FROM sites s WHERE workspace_id=? AND user_id IN(0,?) ORDER BY updated_at DESC LIMIT 4", time.Now().UTC().AddDate(0, 0, -6).Format(time.DateOnly), c.WSID(), c.UID())
	sheets, _ := db.All("SELECT s.*,(SELECT COUNT(*) FROM sheet_rows r WHERE r.sheet_id=s.id) AS n,(SELECT COUNT(*) FROM sheet_rows r WHERE r.sheet_id=s.id AND r.source='form' AND r.created_at>?) AS fresh FROM sheets s WHERE workspace_id=? AND user_id IN(0,?) ORDER BY updated_at DESC LIMIT 4", platform.Now()-7*86400, c.WSID(), c.UID())
	jobs, _ := db.All("SELECT j.*,(SELECT state FROM job_runs r WHERE r.job_id=j.id AND try=0 ORDER BY id DESC LIMIT 1) AS last FROM jobs j WHERE workspace_id=? AND user_id=? ORDER BY active DESC,next_at LIMIT 4", c.WSID(), c.UID())
	used, lim := s.used(c.WSID())
	return "dash", Row{"Title": "Home", "Files": files, "Sites": sites, "Sheets": sheets, "Jobs": jobs, "Used": size(used), "UsedN": used, "Limit": lim, "LimitText": size(max(lim, 0)), "Edit": c.Can("editor")}, nil
}
