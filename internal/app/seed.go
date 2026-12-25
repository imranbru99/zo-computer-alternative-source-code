package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"time"

	"github.com/imranbru99/zo-computer-alternative-source-code/internal/platform"
)

var booted *service

// starter gives a new person something to look at.
func (s *service) starter(ws, owner int64) error {
	sp := space{ws, owner}
	if _, err := s.save(sp, owner, "Welcome.md", []byte("# Welcome to your shelf\n\nThis is a text file. Press **Edit** to change it. Every save keeps the version before.\n\n- Drop files into the list to upload them\n- Put a page named `index.md` into a folder and make a site from it\n- Give a table a form and send its address to people\n- Type what you want under **Ask**, for example `new folder Recipes`\n"), 0, ""); err != nil {
		return err
	}
	_, err := s.save(sp, owner, "My first page/index.md", []byte("# Hello\n\nThis folder can become a small website. Open **Sites**, choose the folder and look at the draft.\n"), 0, "")
	return err
}

// bed is a small drawn picture of garden beds seen from above.
func bed(seed int64, w, h int) []byte {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	soil, path1 := color.RGBA{94, 71, 52, 255}, color.RGBA{214, 205, 172, 255}
	leaf := []color.RGBA{{122, 150, 62, 255}, {74, 112, 52, 255}, {178, 190, 88, 255}, {196, 72, 44, 255}, {226, 168, 58, 255}}
	r := uint64(seed)*2654435761 + 17
	rnd := func(n int) int { r = r*6364136223846793005 + 1442695040888963407; return int((r >> 33) % uint64(n)) }
	const cols, rows = 4, 2
	for y := range h {
		for x := range w {
			bx, by := x*cols%w*100/w, y*rows%h*100/h
			c := path1
			if bx > 7 && bx < 93 && by > 9 && by < 91 {
				c = soil
			}
			m.SetRGBA(x, y, c)
		}
	}
	dot := func(cx, cy, rad int, c color.RGBA) {
		for y := -rad; y <= rad; y++ {
			for x := -rad; x <= rad; x++ {
				if a := math.Atan2(float64(y), float64(x)); math.Hypot(float64(x), float64(y)) < float64(rad)*(.8+.2*math.Cos(6*a)) && image.Pt(cx+x, cy+y).In(m.Rect) {
					m.SetRGBA(cx+x, cy+y, c)
				}
			}
		}
	}
	for b := range cols * rows {
		c, n := leaf[(b+rnd(5))%5], 3+rnd(3)
		x0, y0 := b%cols*w/cols, b/cols*h/rows
		bw, bh := w/cols, h/rows
		for i := range n {
			for j := range n {
				x, y := x0+bw*(2*i+2)/(2*n+2)+rnd(5), y0+bh*(2*j+2)/(2*n+2)+rnd(5)
				rad := min(bw, bh) / (2*n + 1)
				dot(x, y, rad, color.RGBA{c.R / 2, c.G / 2, c.B / 2, 255})
				dot(x-2, y-2, rad-2, c)
			}
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, m)
	return b.Bytes()
}

const gardenCSS = `:root{--ink:#26301a;--leaf:#5d7a2c;--red:#b9411f}
*{box-sizing:border-box}body{margin:0;font:18px/1.6 "Noto Sans",system-ui,sans-serif;color:var(--ink);background:#f6f7ea}
header,main,footer{max-width:960px;margin:auto;padding:24px}header{display:flex;justify-content:space-between;align-items:baseline}
header b{font-size:1.2rem}nav a{margin-left:20px;color:var(--leaf)}h1{font-size:3.2rem;line-height:1.05;margin:.4em 0 .3em;max-width:12em}
img{width:100%;border-radius:4px}.now{display:grid;grid-template-columns:repeat(3,1fr);gap:28px;margin:32px 0}.now h2{color:var(--red);font-size:1.1rem;margin:0}
button{font:inherit;background:var(--leaf);color:#fff;border:0;border-radius:4px;padding:10px 18px;cursor:pointer}footer{color:#6a7355;font-size:.9rem}
@media(max-width:640px){.now{grid-template-columns:1fr}h1{font-size:2.2rem}}
`

const gardenHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Mill Lane Allotments</title><link rel="stylesheet" href="style.css"></head>
<body><header><b>Mill Lane Allotments</b><nav><a href="plots.html">Plots</a><a href="visit.html">Open day</a></nav></header>
<main><h1>Forty plots behind the old mill</h1><p>We grow vegetables, swap seeds and share one very slow kettle.</p>
<img src="img/beds.png" alt="Garden beds from above" width="960" height="420">
<div class="now"><div><h2>Sow now</h2><p id="sow">Broad beans, garlic, winter lettuce.</p></div><div><h2>Water</h2><p>The tap at the gate is off from November to March.</p></div><div><h2>Open day</h2><p>The first Saturday in May, from ten to four.</p></div></div>
<p><button id="b">What else can I sow this month?</button></p></main>
<footer>Run by the plot holders.</footer><script src="sow.js"></script></body></html>
`

const gardenJS = `const sow = ["Garlic, broad beans", "Onion seed, sweet peas", "Tomatoes inside, peas", "Carrots, beetroot, chard", "Runner beans, courgettes", "Leeks, kale", "Winter cabbage", "Spinach, turnips", "Winter lettuce", "Garlic", "Broad beans", "Nothing. Drink tea."];
document.getElementById("b").onclick = () => { document.getElementById("sow").textContent = sow[new Date().getMonth()] + "."; };
`

// Seed fills the demo workspace.
func Seed(a *platform.App, ws, owner int64) error {
	s, db, now := booted, a.DB, platform.Now()
	id := func(mail string) int64 { return db.Int("SELECT id FROM users WHERE email=?", mail+"@demo.test") }
	me, team := space{ws, owner}, space{ws, 0}
	_, _ = db.Run("UPDATE users SET timezone='Europe/London' WHERE id=?", owner)
	put := func(sp space, by int64, p, text string) (Row, error) { return s.save(sp, by, p, []byte(text), -1, "") }
	var z bytes.Buffer
	zw := zip.NewWriter(&z)
	for _, f := range [][2]string{{"letters/2025-spring.md", "# Spring letter\n\nThe kettle works again.\n"}, {"letters/2025-autumn.md", "# Autumn letter\n\nWe counted 212 pumpkins.\n"}, {"readme.txt", "Letters of the last year.\n"}} {
		w, _ := zw.Create(f[0])
		_, _ = w.Write([]byte(f[1]))
	}
	_ = zw.Close()
	const pdf = "%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj 2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj 3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 300 200]>>endobj\ntrailer<</Root 1 0 R>>\n%%EOF\n"
	for _, f := range [][2]string{
		{"Garden site/index.html", gardenHTML}, {"Garden site/style.css", gardenCSS}, {"Garden site/sow.js", gardenJS}, {"Garden site/img/beds.png", string(bed(4, 1200, 520))},
		{"Garden site/plots.html", "<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\"><title>Plots</title><link rel=\"stylesheet\" href=\"style.css\"></head><body><header><b>Mill Lane Allotments</b><nav><a href=\"./\">Home</a><a href=\"visit.html\">Open day</a></nav></header><main><h1>Plots</h1><p>Thirty-seven plots are taken. Three are free: 8, 21 and 33.</p></main></body></html>"},
		{"Garden site/visit.html", "<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\"><title>Open day</title><link rel=\"stylesheet\" href=\"style.css\"></head><body><header><b>Mill Lane Allotments</b><nav><a href=\"./\">Home</a><a href=\"plots.html\">Plots</a></nav></header><main><h1>Open day</h1><p>Come on the first Saturday in May. Tea is free, cake is not.</p></main></body></html>"},
		{"Reading list/index.md", "# What I am reading\n\n| Book | Why |\n| --- | --- |\n| Seeds of change | For the talk in March |\n| The winter kitchen | Soup |\n\nLast change in winter. More on [the second page](older.md).\n"},
		{"Reading list/older.md", "# Older books\n\n1. A small field guide to moss\n2. Bread without a machine\n"},
		{"Papers/Insurance 2026.pdf", pdf}, {"Papers/Water contract.pdf", pdf}, {"Papers/Letters 2025.zip", z.String()},
		{"Recipes/Plum jam.md", "# Plum jam\n\n- 2 kg plums\n- 1 kg sugar\n- 1 lemon\n\nCook the plums **without** water. Add the sugar when they fall apart.\n"},
		{"Recipes/Rye bread.md", "# Rye bread\n\nFeed the starter the evening before.\n\n| What | Grams |\n| --- | --- |\n| Rye flour | 500 |\n| Water | 420 |\n| Salt | 11 |\n"},
		{"Pictures/Beds in May.png", string(bed(9, 1100, 640))}, {"Pictures/Beds in August.png", string(bed(23, 1100, 640))},
		{"Harvest 2026.csv", "Month,Crop,Kilos\nJune,Peas,14\nJune,Strawberries,9.5\nJuly,Beans,22\nAugust,Tomatoes,61\nSeptember,Pumpkins,138\n"},
		{"todo.md", "# To do\n\n- Order seed potatoes\n- Mend the fence at plot 12\n"},
		{"offer-fence.pdf", pdf}, {"map-of-plots.pdf", pdf},
	} {
		if _, err := put(me, owner, f[0], f[1]); err != nil {
			return err
		}
	}
	for _, v := range []string{"# To do\n\n- Order seed potatoes\n- Mend the fence at plot 12\n- Ask Mahin about the kettle\n", "# To do\n\n- Order seed potatoes (25 kg)\n- Ask Mahin about the kettle\n- Write to the water company\n"} {
		if _, err := put(me, owner, "todo.md", v); err != nil {
			return err
		}
	}
	for _, f := range []struct {
		by      int64
		p, text string
	}{{owner, "Minutes/2026-03.md", "# Minutes, March 2026\n\nPresent: Olivia, Mahin, Elena.\n\n1. The gate gets a new lock\n2. Elena prints the open day poster\n"}, {id("manager"), "Minutes/2026-04.md", "# Minutes, April 2026\n\nPresent: Olivia, Mahin, Elena, Victor.\n\n1. Tea for the open day: Victor\n"}, {id("editor"), "Poster/poster-text.md", "# Open day\n\nFirst Saturday in May, ten to four.\n"}, {id("manager"), "Rules.md", "# Rules of the plots\n\n- Close the gate\n- No fires before noon\n- Bring back the wheelbarrow\n"}} {
		if _, err := put(team, f.by, f.p, f.text); err != nil {
			return err
		}
	}
	for _, m := range []string{"manager", "editor", "viewer"} {
		if _, err := put(space{ws, id(m)}, id(m), "Private note.md", "# A private note\n\nOnly this person can read it.\n"); err != nil {
			return err
		}
	}
	who := &ctx{App: a, User: Row{"id": owner}, WS: Row{"id": ws}, Role: "owner"}
	mk := func(path, title, slug, access string) (int64, error) {
		var n int64
		return n, s.do(ws, func(t tx) error {
			f, err := find(t, me, path)
			if err != nil {
				return err
			}
			if n, err = s.newSite(t, who, f.I("id"), title, slug); err != nil {
				return err
			}
			_, err = t.Exec("UPDATE sites SET access=? WHERE id=?", access, n)
			return err
		})
	}
	garden, err := mk("Garden site", "Mill Lane Allotments", "mill-lane", "public")
	if err != nil {
		return err
	}
	reading, err := mk("Reading list", "Reading list", "olivias-books", "link")
	if err != nil {
		return err
	}
	for i, x := range []int64{garden, garden, reading} {
		if err := s.do(ws, func(t tx) error {
			r, err := t.One("SELECT * FROM sites WHERE id=?", x)
			if err != nil {
				return err
			}
			_, _, err = s.publish(t, r, owner, !s.site.set(), []string{"First version", "Sowing calendar", ""}[i])
			return err
		}); err != nil {
			return err
		}
	}
	_, _ = db.Run("UPDATE releases SET created_at=created_at-86400*9 WHERE site_id=? AND n=1", garden)
	for i := range 14 {
		day := time.Now().UTC().AddDate(0, 0, -i).Format(time.DateOnly)
		for j, p := range []string{"index.html", "visit.html", "plots.html"} {
			_, _ = db.Insert("visits", Row{"site_id": garden, "day": day, "path": p, "n": []int{31, 12, 7}[j] + (i*7+j*5)%19 - i})
		}
		_, _ = db.Insert("visits", Row{"site_id": reading, "day": day, "path": "index.md", "n": 1 + i%3})
	}
	if _, err := put(me, owner, "Garden site/visit.html", "<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\"><title>Open day</title><link rel=\"stylesheet\" href=\"style.css\"></head><body><header><b>Mill Lane Allotments</b><nav><a href=\"./\">Home</a><a href=\"plots.html\">Plots</a></nav></header><main><h1>Open day</h1><p>Come on Saturday, 2 May. Tea is free, cake is not. Dogs are welcome on a lead.</p></main></body></html>"); err != nil {
		return err
	}
	// tables
	table := func(sp space, name string, ks []col, rs [][]string, source string) (int64, error) {
		var n int64
		return n, s.do(ws, func(t tx) error {
			var err error
			if n, err = t.newSheet(sp, owner, name, ks); err != nil {
				return err
			}
			made, err := cols(t, n)
			if err != nil {
				return err
			}
			for i, r := range rs {
				at := -1
				d, err := cells(made, func(col) string { at++; return r[at] })
				if err != nil {
					return err
				}
				k, err := t.addRow(n, d, source, i < len(rs)-2 || source != "form")
				if err != nil {
					return err
				}
				if _, err := t.Exec("UPDATE sheet_rows SET created_at=? WHERE id=?", now-int64(len(rs)-i)*21000, k); err != nil {
					return err
				}
			}
			return nil
		})
	}
	guests, err := table(me, "Open day guests", []col{{Name: "Name", Required: true}, {Name: "Email", Kind: "email", Required: true}, {Name: "People", Kind: "number"}, {Name: "Brings", Kind: "choice", Choices: []string{"Cake", "Seeds", "Tools", "Nothing"}}, {Name: "Message", Kind: "long"}}, [][]string{
		{"Priya Shah", "priya@example.com", "2", "Cake", "Lemon drizzle, without nuts."}, {"Tom Okafor", "tom@example.com", "4", "Nothing", "Is there a place for bicycles?"}, {"Greta Lind", "greta@example.com", "1", "Seeds", "Beans from my grandmother."}, {"Samir Haddad", "samir@example.com", "3", "Tools", ""}, {"Ana Costa", "ana@example.com", "2", "Seeds", "Kale and chard."}, {"Jo Wren", "jo@example.com", "5", "Cake", "We come after lunch."},
	}, "form")
	if err != nil {
		return err
	}
	_, _ = db.Run("UPDATE sheets SET form_on=1,form_title='Come to the open day',form_text='First Saturday in May, ten to four, at the gate behind the old mill. Tell us that you are coming, so that there is enough tea.',form_thanks='Thank you. See you at the gate.',form_max=200,view_on=1,view_text='Who comes to the open day.' WHERE id=?", guests)
	_, _ = db.Run("UPDATE sheet_cols SET in_view=1 WHERE sheet_id=? AND name IN('Name','People','Brings')", guests)
	if _, err := table(team, "Seed swap", []col{{Name: "Seed", Required: true}, {Name: "From"}, {Name: "Packets", Kind: "number"}, {Name: "Sow until", Kind: "date"}}, [][]string{{"Broad bean Aquadulce", "Elena", "6", "2027-02-28"}, {"Kale Nero", "Olivia", "3", "2026-07-15"}, {"Beetroot Chioggia", "Mahin", "4", "2026-06-30"}, {"Sweet pea", "Victor", "9", "2026-04-20"}}, "person"); err != nil {
		return err
	}
	// kit modules
	letter, _ := db.Insert("snippets", Row{"workspace_id": ws, "created_by": owner, "name": "Guest list as a page", "about": "Weekly overview of the answers", "body": "# Open day: who is coming\n\n{{count}} answers until {{weekday}}, {{date}}.\n\n{{table}}\n\n## Messages\n\n{{#rows}}\n- **{{Name}}**: {{Message}}\n{{/rows}}\n", "created_at": now, "updated_at": now})
	_, _ = db.Insert("snippets", Row{"workspace_id": ws, "created_by": owner, "name": "One line for a log", "about": "Adds a dated line", "body": "{{date}} {{time}}  {{count}} rows", "created_at": now, "updated_at": now})
	_, _ = db.Insert("addresses", Row{"workspace_id": ws, "created_by": owner, "name": "Weather station", "url": "https://weather.example.com/api/today", "auth": a.Seal("Bearer demo"), "created_at": now, "updated_at": now})
	// a job that has really run
	st, _ := json.Marshal([]step{{Do: "table", Sheet: guests, Limit: 200}, {Do: "fill", Template: letter}, {Do: "write", Path: "Reports/Guests {{date}}.md", Mode: "replace"}, {Do: "mail", Subject: "{{count}} guests so far"}})
	j := Row{"workspace_id": ws, "user_id": owner, "name": "Guest list on Fridays", "steps": string(st), "every": "week", "weekday": 5, "at": "17:00", "active": 1, "created_at": now, "updated_at": now}
	j["next_at"] = next(Row{"every": "week", "weekday": int64(5), "at": "17:00"}, time.Now().In(s.zone(owner))).Unix()
	job, err := db.Insert("jobs", j)
	if err != nil {
		return err
	}
	j["id"] = job
	log, err := s.runJob(context.Background(), j, false)
	if err != nil {
		return fmt.Errorf("demo job: %w", err)
	}
	b, _ := json.Marshal(log)
	_, _ = db.Insert("job_runs", Row{"job_id": job, "state": "done", "log": string(b), "created_at": now - 60, "done_at": now - 59})
	st, _ = json.Marshal([]step{{Do: "publish", Site: garden}})
	_, _ = db.Insert("jobs", Row{"workspace_id": ws, "user_id": owner, "name": "Publish the garden site at night", "steps": string(st), "every": "day", "at": "03:00", "created_at": now, "updated_at": now})
	_, _ = db.Run("UPDATE nodes SET updated_at=updated_at-(length(name)*7919%23)*13000 WHERE workspace_id=? AND name NOT IN('todo.md','visit.html') AND name NOT LIKE 'Guests%'", ws)
	_, _ = db.Run("UPDATE versions SET created_at=created_at-(3-ver)*9000 WHERE node_id IN(SELECT id FROM nodes WHERE name='todo.md')")
	// a conversation
	talk := func(text string) (int64, error) {
		_, _ = db.Insert("talk", Row{"workspace_id": ws, "user_id": owner, "role": "user", "body": text, "created_at": now})
		n, err := db.Insert("talk", Row{"workspace_id": ws, "user_id": owner, "role": "assistant", "body": "", "state": "working", "created_at": now})
		if err == nil {
			w, _ := db.One("SELECT * FROM workspaces WHERE id=?", ws)
			s.reply(context.Background(), &ctx{App: a, User: Row{"id": owner}, WS: w, Role: "owner"}, n, text)
		}
		return n, err
	}
	if _, err := talk("find kettle"); err != nil {
		return err
	}
	_, err = talk("move all pdf files to Papers")
	return err
}
