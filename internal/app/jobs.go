package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/imranbru99/zo-computer-alternative-source-code/internal/agent"
	"github.com/imranbru99/zo-computer-alternative-source-code/internal/platform"
)

const (
	maxSteps  = 12
	maxFetch  = 1 << 20
	jobTime   = 2 * time.Minute
	keepRuns  = 30
	stopAfter = 5 // failures in a row
)

// step is one block of a job. Which fields count depends on Do.
type step struct {
	Do       string `json:"do"`
	URL      string `json:"url,omitempty"`
	Address  int64  `json:"address,omitempty"`
	Sheet    int64  `json:"sheet,omitempty"`
	Days     int    `json:"days,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	Template int64  `json:"template,omitempty"`
	Text     string `json:"text,omitempty"`
	Path     string `json:"path,omitempty"`
	Mode     string `json:"mode,omitempty"`
	Subject  string `json:"subject,omitempty"`
	Site     int64  `json:"site,omitempty"`
}

// block describes a kind of step for the pages.
type block struct{ Key, Label, Help string }

var blocks = []block{
	{"fetch", "Read an address", "Fetches a web page or JSON. The text is {{page}}."},
	{"table", "Take rows from a table", "The rows are {{table}}, {{count}} and {{#rows}}…{{/rows}}."},
	{"fill", "Fill a template", "Puts the collected values into a text. The result is {{text}}."},
	{"write", "Write a file", "Saves {{text}} under a path. Earlier contents stay in the versions."},
	{"mail", "Send yourself a mail", "Sends {{text}} to your own address, and to nobody else."},
	{"publish", "Publish a site", "Makes a new release from the folder of a site."},
}

func blockLabel(k string) string {
	for _, b := range blocks {
		if b.Key == k {
			return b.Label
		}
	}
	return k
}

// entry is one line in the log of a run.
type entry struct {
	Title string `json:"title"`
	Text  string `json:"text"`
	Bad   bool   `json:"bad,omitempty"`
}

func stepsOf(j Row) []step {
	out := []step{}
	_ = json.Unmarshal([]byte(j.S("steps")), &out)
	return out
}

// checkStep reads a step from a form and makes sure that it only refers to things the person may use.
func (s *service) checkStep(c *ctx, do string) (step, error) {
	db := s.a.DB
	num := func(k string) int64 { return Row{"n": c.F(k)}.I("n") }
	x := step{Do: do}
	switch do {
	case "fetch":
		x.Address, x.URL = num("address"), c.F("url")
		if x.Address > 0 {
			if r, _ := s.a.Record("addresses", c.WSID(), x.Address); r == nil {
				return x, platform.ErrNotFound
			}
			x.URL = ""
			return x, nil
		}
		u, err := url.Parse(x.URL)
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || len(x.URL) > 2000 {
			return x, fail("Enter an address that starts with https:// or http://, or choose a saved one.")
		}
	case "table":
		x.Sheet, x.Days, x.Limit = num("sheet"), int(num("days")), int(num("limit"))
		if _, err := s.sheet(db, c, x.Sheet, false); err != nil {
			return x, fail("Choose a table.")
		}
		if x.Limit <= 0 || x.Limit > 1000 {
			x.Limit = 200
		}
		x.Days = min(max(x.Days, 0), 3650)
	case "fill":
		x.Template, x.Text = num("template"), c.R.FormValue("text")
		if x.Template > 0 {
			if r, _ := s.a.Record("snippets", c.WSID(), x.Template); r == nil {
				return x, platform.ErrNotFound
			}
			x.Text = ""
			return x, nil
		}
		if strings.TrimSpace(x.Text) == "" {
			return x, fail("Write a text or choose a template.")
		}
		if err := checkTemplate(x.Text); err != nil {
			return x, err
		}
	case "write":
		x.Path, x.Mode = c.F("path"), c.F("mode")
		if err := checkTemplate(x.Path); err != nil {
			return x, err
		}
		if x.Mode != "append" {
			x.Mode = "replace"
		}
		sp, ns, err := where(c, data{now: time.Now()}.fill(x.Path))
		if err != nil {
			return x, err
		}
		if len(ns) == 0 || path.Ext(ns[len(ns)-1]) == "" {
			return x, fail("Give a path with a file name, for example Reports/{{date}}.md.")
		}
		if sp.user == 0 && !c.Can("editor") {
			return x, platform.ErrForbidden
		}
	case "mail":
		if x.Subject = c.F("subject"); x.Subject == "" {
			return x, fail("Give the mail a subject.")
		}
		if err := checkTemplate(x.Subject); err != nil {
			return x, err
		}
	case "publish":
		x.Site = num("site")
		if _, err := s.siteOf(db, c, x.Site, true); err != nil {
			return x, fail("Choose a site.")
		}
	default:
		return x, fail("Choose a block.")
	}
	return x, nil
}

func (s *service) job(c *ctx, id int64) (Row, error) {
	j, err := s.a.DB.One("SELECT * FROM jobs WHERE id=? AND workspace_id=? AND user_id=?", id, c.WSID(), c.UID())
	if err == nil && j == nil {
		err = platform.ErrNotFound
	}
	return j, err
}

// next returns the first time after t that a schedule names, in the zone of the person.
func next(j Row, t time.Time) time.Time {
	h, m := 8, 0
	if p, err := time.Parse("15:04", j.S("at")); err == nil {
		h, m = p.Hour(), p.Minute()
	}
	if j.S("every") == "hour" {
		n := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), m, 0, 0, t.Location())
		for !n.After(t) {
			n = n.Add(time.Hour)
		}
		return n
	}
	for d := range 400 {
		n := time.Date(t.Year(), t.Month(), t.Day()+d, h, m, 0, 0, t.Location())
		if !n.After(t) {
			continue
		}
		switch j.S("every") {
		case "day":
			return n
		case "workday":
			if n.Weekday() != time.Saturday && n.Weekday() != time.Sunday {
				return n
			}
		case "week":
			if int64(n.Weekday()) == j.I("weekday") {
				return n
			}
		case "month":
			if n.Day() == 1 {
				return n
			}
		default:
			return time.Time{}
		}
	}
	return time.Time{}
}

func (s *service) enqueue(job int64, try bool) (int64, error) {
	// one waiting or running run for each job
	n, err := s.a.DB.Changed("INSERT INTO job_runs(job_id,try,state,created_at) SELECT ?1,?2,'queued',?3 WHERE NOT EXISTS(SELECT 1 FROM job_runs WHERE job_id=?1 AND state IN('queued','running'))", job, try, platform.Now())
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, fail("This job is already running.")
	}
	return s.a.DB.Int("SELECT MAX(id) FROM job_runs WHERE job_id=?", job), nil
}

// schedule queues the jobs that are due.
func (s *service) schedule(context.Context) {
	now := platform.Now()
	js, _ := s.a.DB.All("SELECT * FROM jobs WHERE active=1 AND next_at>0 AND next_at<=? ORDER BY next_at LIMIT 100", now)
	for _, j := range js {
		at := next(j, time.Now().In(s.zone(j.I("user_id"))))
		n, err := s.a.DB.Changed("UPDATE jobs SET next_at=? WHERE id=? AND next_at=?", at.Unix(), j.I("id"), j.I("next_at"))
		if err != nil || n == 0 {
			continue
		}
		if !s.may(s.a.DB, j.I("workspace_id"), j.I("user_id"), "editor") {
			_, _ = s.a.DB.Run("UPDATE jobs SET active=0 WHERE id=?", j.I("id"))
			continue
		}
		_, _ = s.enqueue(j.I("id"), false)
	}
}

// runNext takes one waiting run.
func (s *service) runNext(bg context.Context) {
	db := s.a.DB
	r, err := db.One("UPDATE job_runs SET state='running' WHERE id=(SELECT id FROM job_runs WHERE state='queued' ORDER BY id LIMIT 1) RETURNING *")
	if err != nil || r == nil {
		return
	}
	j, _ := db.One("SELECT * FROM jobs WHERE id=?", r.I("job_id"))
	if j == nil {
		return
	}
	limit, cancel := context.WithTimeout(bg, jobTime)
	defer cancel()
	log, err := s.runJob(limit, j, r.B("try"))
	state := "done"
	if err != nil {
		state = "failed"
	}
	b, _ := json.Marshal(log)
	if _, e := db.Run("UPDATE job_runs SET state=?,log=?,done_at=? WHERE id=?", state, string(b), platform.Now(), r.I("id")); e != nil {
		slog.Error("job", "err", e)
	}
	_, _ = db.Run("DELETE FROM job_runs WHERE job_id=? AND state IN('done','failed') AND id NOT IN(SELECT id FROM job_runs WHERE job_id=? ORDER BY id DESC LIMIT ?)", j.I("id"), j.I("id"), keepRuns)
	s.a.Hub.Publish(fmt.Sprintf("user:%d", j.I("user_id")), "job", Row{"id": j.I("id"), "state": state})
	if r.B("try") {
		return
	}
	if state == "done" {
		_, _ = db.Run("UPDATE jobs SET fails=0 WHERE id=?", j.I("id"))
		return
	}
	_, _ = db.Run("UPDATE jobs SET fails=fails+1 WHERE id=?", j.I("id"))
	link := "/app/jobs/" + j.S("id")
	if n, _ := db.Changed("UPDATE jobs SET active=0 WHERE id=? AND active=1 AND fails>=?", j.I("id"), stopAfter); n > 0 {
		s.a.Notify(j.I("user_id"), "“"+j.S("name")+"” failed 5 times in a row and was switched off", link)
	} else if db.Int("SELECT fails FROM jobs WHERE id=?", j.I("id")) == 1 {
		s.a.Notify(j.I("user_id"), "“"+j.S("name")+"” did not finish", link)
	}
}

// runJob works through the steps. A try reads and fills, but only tells what it would write, send or publish.
func (s *service) runJob(c context.Context, j Row, try bool) (log []entry, err error) {
	db, ws, uid := s.a.DB, j.I("workspace_id"), j.I("user_id")
	title := "Start"
	defer func() {
		if v := recover(); v != nil {
			slog.Error("job", "value", v)
			err = errors.New("stopped")
			log = append(log, entry{title, "Something went wrong on the server.", true})
		} else if err != nil {
			msg := "This step did not work."
			var f *agent.Failure
			switch {
			case isUser(err):
				msg = err.Error()
			case errors.As(err, &f):
				msg = f.Error()
			case errors.Is(err, context.DeadlineExceeded):
				msg = "The job took longer than two minutes."
			case errors.Is(err, platform.ErrNotFound):
				msg = "Something that this step needs is no longer there."
			case errors.Is(err, platform.ErrForbidden):
				msg = "Your role no longer includes this."
			default:
				slog.Error("job step", "err", err)
			}
			log = append(log, entry{title, msg, true})
		}
	}()
	m, _ := db.One("SELECT m.role,u.* FROM members m JOIN users u ON u.id=m.user_id WHERE m.workspace_id=? AND m.user_id=?", ws, uid)
	w, _ := db.One("SELECT * FROM workspaces WHERE id=?", ws)
	if !s.may(db, ws, uid, "editor") {
		return log, fail("The owner of this job may no longer run jobs here.")
	}
	who := &ctx{App: s.a, User: m, WS: w, Role: m.S("role")}
	if !try {
		if err := s.a.Spend(ws, "runs", 1); err != nil {
			return log, err
		}
	}
	d := data{now: time.Now().In(s.zone(uid))}
	steps := stepsOf(j)
	if len(steps) == 0 {
		return log, fail("The job has no steps.")
	}
	for _, x := range steps {
		title = blockLabel(x.Do)
		if err := c.Err(); err != nil {
			return log, err
		}
		say := ""
		switch x.Do {
		case "fetch":
			addr, auth := x.URL, ""
			if x.Address > 0 {
				r, _ := s.a.Record("addresses", ws, x.Address)
				if r == nil {
					return log, platform.ErrNotFound
				}
				addr, auth, say = r.S("url"), s.a.Open(r.S("auth")), r.S("name")
			} else {
				u, _ := url.Parse(addr)
				say = u.Host
			}
			if d.page, err = s.fetch(c, addr, auth); err != nil {
				return log, err
			}
			d.text = d.page
			say = fmt.Sprintf("%s: %s of text. It begins with: %s", say, size(int64(len(d.page))), platform.Trunc(200, d.page))
		case "table":
			t, err := s.sheet(db, who, x.Sheet, false)
			if err != nil {
				return log, err
			}
			if d.cols, err = cols(db, x.Sheet); err != nil {
				return log, err
			}
			q, args := "", []any{}
			if x.Days > 0 {
				q, args = " AND created_at>?", []any{platform.Now() - int64(x.Days)*86400}
			}
			if d.rows, err = rows(db, x.Sheet, q, x.Limit, 0, args...); err != nil {
				return log, err
			}
			slices.Reverse(d.rows)
			d.text = d.table()
			say = fmt.Sprintf("%d rows from %s", len(d.rows), t.S("name"))
		case "fill":
			t := x.Text
			if x.Template > 0 {
				r, _ := s.a.Record("snippets", ws, x.Template)
				if r == nil {
					return log, platform.ErrNotFound
				}
				t = r.S("body")
			}
			if d.text = d.fill(t); len(d.text) > maxText {
				return log, fail("The filled text is larger than %s.", size(maxText))
			}
			say = platform.Trunc(1500, d.text)
		case "write":
			p := d.fill(x.Path)
			if try {
				say = "Would write " + size(int64(len(d.text))) + " to " + p
				break
			}
			if say, err = s.jobWrite(who, p, d.text, x.Mode == "append"); err != nil {
				return log, err
			}
		case "mail":
			sub := platform.Trunc(200, strings.ReplaceAll(d.fill(x.Subject), "\n", " "))
			switch {
			case try:
				say = "Would send “" + sub + "” to " + m.S("email")
			case s.a.Cfg.SMTPHost == "":
				say = "This server has no mail settings, so nothing was sent. The mail would have been “" + sub + "”."
			case !s.a.Allow(fmt.Sprintf("selfmail:%d", uid), 30, 24*time.Hour):
				return log, fail("30 mails were sent today. That is the limit.")
			default:
				s.a.MailPrivate(m.S("email"), sub, platform.Trunc(200000, d.text))
				say = "“" + sub + "” handed to the mail server for " + m.S("email")
			}
		case "publish":
			y, err := s.siteOf(db, who, x.Site, true)
			if err != nil {
				return log, err
			}
			if try {
				say = "Would publish " + y.S("title")
				break
			}
			var n int64
			if err := s.do(ws, func(t tx) error {
				if y, err = s.siteOf(t, who, x.Site, true); err != nil {
					return err
				}
				// a job repeats what a person has already decided for this site
				plain := t.Int("SELECT plain FROM releases WHERE id=?", y.I("release_id")) == 1
				if y.I("release_id") == 0 {
					return fail("Publish %s once by hand before a job does it.", y.S("title"))
				}
				n, _, err = s.publish(t, y, uid, plain, "Job: "+j.S("name"))
				return err
			}); err != nil {
				return log, err
			}
			say = fmt.Sprintf("%s, release %d", y.S("title"), n)
		}
		log = append(log, entry{Title: title, Text: say})
	}
	return log, nil
}

func (s *service) jobWrite(who *ctx, p, text string, add bool) (string, error) {
	sp, ns, err := where(who, p)
	if err != nil {
		return "", err
	}
	if len(ns) == 0 {
		return "", fail("The path has no file name.")
	}
	if sp.user == 0 && !who.Can("editor") {
		return "", platform.ErrForbidden
	}
	full := sp.prefix() + strings.Join(ns, "/")
	for range 3 { // somebody may save the file at the same moment
		old, err := find(s.a.DB, sp, strings.Join(ns, "/"))
		if err != nil {
			return "", err
		}
		body := text
		if old != nil && old.B("text") {
			b, err := s.current(old)
			if err != nil {
				continue
			}
			if add {
				body = strings.TrimRight(string(b), "\n") + "\n" + text
			}
			if body == string(b) {
				return full + " already has this text", nil
			}
		} else if old != nil && add {
			return "", fail("%s is not a text file.", full)
		}
		if len(body) > maxText {
			return "", fail("%s would grow beyond %s.", full, size(maxText))
		}
		_, err = s.save(sp, who.UID(), strings.Join(ns, "/"), []byte(body), old.I("ver"), "Job")
		if err == errOld {
			continue
		}
		return size(int64(len(body))) + " in " + full, err
	}
	return "", errOld
}

// fetch reads a public address. A key is sent only to the host it was saved for.
func (s *service) fetch(c context.Context, addr, auth string) (string, error) {
	cl := agent.Client(s.a.Cfg.AllowPrivateNet, 30*time.Second)
	first := ""
	cl.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if auth != "" && (r.URL.Host != first || r.URL.Scheme != via[0].URL.Scheme) {
			return errAway
		}
		return nil
	}
	r, err := http.NewRequestWithContext(c, http.MethodGet, addr, nil)
	if err != nil {
		return "", fail("The address cannot be read.")
	}
	first = r.URL.Host
	r.Header.Set("User-Agent", "Mozilla/5.0 (compatible; LarderJob/1.0)")
	r.Header.Set("Accept", "text/html,application/json,text/plain,*/*;q=0.5")
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	res, err := cl.Do(r)
	if err != nil {
		if errors.Is(err, errAway) {
			return "", fail("The address sends visitors to another server, and the key is not sent there.")
		}
		if c.Err() != nil {
			return "", c.Err()
		}
		return "", fail("The address did not answer, or it is not a public address.")
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return "", fail("The address answered with status %d.", res.StatusCode)
	}
	ct := strings.ToLower(res.Header.Get("Content-Type"))
	b, err := io.ReadAll(io.LimitReader(res.Body, maxFetch+1))
	if err != nil {
		return "", fail("The connection broke while reading.")
	}
	if len(b) > maxFetch {
		return "", fail("The page is larger than %s.", size(maxFetch))
	}
	if !isText(b) || ct != "" && !strings.HasPrefix(ct, "text/") && !strings.Contains(ct, "json") && !strings.Contains(ct, "xml") {
		return "", fail("The address does not return text.")
	}
	if strings.Contains(ct, "html") {
		return strings.TrimSpace(agent.Text(string(b))), nil
	}
	return strings.TrimSpace(string(b)), nil
}

var errAway = errors.New("redirect to another host")

func (s *service) jobRoutes() {
	a, db := s.a, s.a.DB
	a.Member("GET /app/jobs", "editor", func(c *ctx) error {
		js, err := db.All("SELECT j.*,(SELECT state FROM job_runs r WHERE r.job_id=j.id AND try=0 ORDER BY id DESC LIMIT 1) AS last,(SELECT created_at FROM job_runs r WHERE r.job_id=j.id AND try=0 ORDER BY id DESC LIMIT 1) AS last_at FROM jobs j WHERE workspace_id=? AND user_id=? ORDER BY name", c.WSID(), c.UID())
		if err != nil {
			return err
		}
		for _, j := range js {
			names := []string{}
			for _, x := range stepsOf(j) {
				names = append(names, blockLabel(x.Do))
			}
			j["Steps"] = names
		}
		return c.Render("jobs", Row{"Title": "Jobs", "Rows": js, "Blocks": blocks})
	})
	a.Member("POST /app/jobs", "editor", func(c *ctx) error {
		if c.F("name") == "" {
			return fail("Give the job a name.")
		}
		if db.Int("SELECT COUNT(*) FROM jobs WHERE workspace_id=? AND user_id=?", c.WSID(), c.UID()) >= 100 {
			return fail("You can have 100 jobs.")
		}
		now := platform.Now()
		id, err := db.Insert("jobs", Row{"workspace_id": c.WSID(), "user_id": c.UID(), "name": platform.Trunc(80, c.F("name")), "created_at": now, "updated_at": now})
		if err != nil {
			return err
		}
		return c.Go(fmt.Sprintf("/app/jobs/%d", id), "")
	})
	a.Member("GET /app/jobs/{id}", "editor", func(c *ctx) error {
		j, err := s.job(c, c.ID("id"))
		if err != nil {
			return err
		}
		sheets, _ := db.All("SELECT id,name,user_id FROM sheets WHERE workspace_id=? AND user_id IN(0,?) ORDER BY name", c.WSID(), c.UID())
		sites, _ := db.All("SELECT id,title FROM sites WHERE workspace_id=? AND user_id IN(0,?) ORDER BY title", c.WSID(), c.UID())
		snips, _ := db.All("SELECT id,name FROM snippets WHERE workspace_id=? ORDER BY name", c.WSID())
		adrs, _ := db.All("SELECT id,name FROM addresses WHERE workspace_id=? ORDER BY name", c.WSID())
		name := func(rs []Row, id int64, k string) string {
			for _, r := range rs {
				if r.I("id") == id {
					return r.S(k)
				}
			}
			return "(no longer there)"
		}
		list := []Row{}
		for i, x := range stepsOf(j) {
			say := ""
			switch x.Do {
			case "fetch":
				if say = x.URL; x.Address > 0 {
					say = name(adrs, x.Address, "name")
				}
			case "table":
				say = fmt.Sprintf("%s, up to %d rows", name(sheets, x.Sheet, "name"), x.Limit)
				if x.Days > 0 {
					say += fmt.Sprintf(" from the last %d days", x.Days)
				}
			case "fill":
				if say = x.Text; x.Template > 0 {
					say = "Template " + name(snips, x.Template, "name")
				}
			case "write":
				if say = x.Path; x.Mode == "append" {
					say += ", added at the end"
				}
			case "mail":
				say = x.Subject
			case "publish":
				say = name(sites, x.Site, "title")
			}
			list = append(list, Row{"N": i + 1, "Do": x.Do, "Label": blockLabel(x.Do), "Say": say, "X": x})
		}
		rs, err := db.All("SELECT * FROM job_runs WHERE job_id=? ORDER BY id DESC LIMIT 12", j.I("id"))
		if err != nil {
			return err
		}
		busy := false
		for _, r := range rs {
			es := []entry{}
			_ = json.Unmarshal([]byte(r.S("log")), &es)
			r["Log"] = es
			busy = busy || r.S("state") == "queued" || r.S("state") == "running"
		}
		return c.Render("job", Row{"Title": j.S("name"), "J": j, "Steps": list, "Runs": rs, "Busy": busy, "Blocks": blocks, "Sheets": sheets, "Sites": sites, "Snippets": snips, "Addresses": adrs, "Zone": c.User.S("timezone"), "Mail": a.Cfg.SMTPHost != "", "Email": c.User.S("email"), "Full": len(list) >= maxSteps, "Days": []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}, "Next": s.nextText(j)})
	})
	a.Member("POST /app/jobs/{id}/steps", "editor", func(c *ctx) error {
		j, err := s.job(c, c.ID("id"))
		if err != nil {
			return err
		}
		st := stepsOf(j)
		i, _ := strconv.Atoi(c.F("n"))
		i-- // the page counts from one
		if do := c.F("move"); do != "" {
			if i < 0 || i >= len(st) {
				return platform.ErrNotFound
			}
			switch {
			case do == "remove":
				st = slices.Delete(st, i, i+1)
			case do == "up" && i > 0:
				st[i], st[i-1] = st[i-1], st[i]
			case do == "down" && i < len(st)-1:
				st[i], st[i+1] = st[i+1], st[i]
			}
		} else {
			x, err := s.checkStep(c, c.F("do"))
			if err != nil {
				return err
			}
			if i >= 0 && i < len(st) {
				st[i] = x
			} else if len(st) >= maxSteps {
				return fail("A job can have 12 steps.")
			} else {
				st = append(st, x)
			}
		}
		b, _ := json.Marshal(st)
		n, err := db.Changed("UPDATE jobs SET steps=?,updated_at=? WHERE id=? AND steps=?", string(b), platform.Now(), j.I("id"), j.S("steps"))
		if err != nil {
			return err
		}
		if n == 0 {
			return fail("The job was changed in another window. Look at it again.")
		}
		return c.Go("/app/jobs/"+j.S("id"), "")
	})
	a.Member("POST /app/jobs/{id}", "editor", func(c *ctx) error {
		j, err := s.job(c, c.ID("id"))
		if err != nil {
			return err
		}
		if !slices.Contains([]string{"hand", "hour", "day", "workday", "week", "month"}, c.F("every")) || c.F("name") == "" {
			return fail("Give the job a name and choose when it runs.")
		}
		if _, err := time.Parse("15:04", c.F("at")); err != nil {
			return fail("Enter a time like 08:30.")
		}
		wd, _ := strconv.Atoi(c.F("weekday"))
		j["every"], j["at"], j["weekday"] = c.F("every"), c.F("at"), int64(min(max(wd, 0), 6))
		on := c.F("active") == "1" && c.F("every") != "hand"
		if on && len(stepsOf(j)) == 0 {
			return fail("Add a step before you switch the job on.")
		}
		at := int64(0)
		if on {
			at = next(j, time.Now().In(s.zone(c.UID()))).Unix()
		}
		if _, err := db.Run("UPDATE jobs SET name=?,every=?,at=?,weekday=?,active=?,fails=0,next_at=?,updated_at=? WHERE id=?", platform.Trunc(80, c.F("name")), j.S("every"), j.S("at"), j.I("weekday"), on, at, platform.Now(), j.I("id")); err != nil {
			return err
		}
		return c.Go("/app/jobs/"+j.S("id"), "Saved.")
	})
	a.Member("POST /app/jobs/{id}/run", "editor", func(c *ctx) error {
		j, err := s.job(c, c.ID("id"))
		if err != nil {
			return err
		}
		if !a.Allow(fmt.Sprintf("jobrun:%d", c.UID()), 20, time.Minute) {
			return fail("Wait a minute before the next run.")
		}
		if _, err := s.enqueue(j.I("id"), c.F("try") == "1"); err != nil {
			return err
		}
		return c.Go("/app/jobs/"+j.S("id"), "")
	})
	a.Member("POST /app/jobs/{id}/delete", "editor", func(c *ctx) error {
		j, err := s.job(c, c.ID("id"))
		if err != nil {
			return err
		}
		if _, err := db.Run("DELETE FROM jobs WHERE id=?", j.I("id")); err != nil {
			return err
		}
		return c.Go("/app/jobs", "Job deleted. Files that it wrote are still there.")
	})
}

func (s *service) nextText(j Row) string {
	if !j.B("active") || j.I("next_at") == 0 {
		return ""
	}
	return time.Unix(j.I("next_at"), 0).In(s.zone(j.I("user_id"))).Format("Monday 2 January, 15:04")
}
