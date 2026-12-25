// Package app contains the product modules.
package app

import "github.com/imranbru99/zo-computer-alternative-source-code/internal/platform"

// Brand is the product description used on every page.
var Brand = platform.Brand{
	Name: "Larder", Tagline: "A home on the server for your files and what you make from them",
	Description: "Larder is a self-hosted home for files, small websites, tables with forms and scheduled jobs. Steer it from menus or by chat: every change is shown first and can be undone.",
	Repo:        "https://github.com/imranbru99/zo-computer-alternative-source-code",
	Features: []platform.Feature{
		{Icon: "folder", Title: "Files with a memory", Text: "Folders, upload in pieces, previews, a text editor, 20 versions of each file, search inside text and a trash that waits 30 days."},
		{Icon: "globe", Title: "Sites from a folder", Text: "Publish a folder, look at the draft first, go back to an earlier release. Public, for people with the link, or for your workspace."},
		{Icon: "list", Title: "Tables that collect answers", Text: "Give a table a form and send the address. Show chosen columns on a public page, or use the rows in a job."},
		{Icon: "clock", Title: "Jobs from safe blocks", Text: "Read an address, take rows from a table, fill a template, write a file, send yourself a mail, publish a site. No code to run."},
		{Icon: "chat", Title: "Say what you want", Text: "Type “move all pdf files to Papers”. You see each change before it happens, and undo takes it back."},
		{Icon: "shield", Title: "Pages kept apart", Text: "Pages with scripts are served from an address of their own, never from the address where you sign in."},
	},
	FAQ: []platform.QA{
		{Q: "Is this a virtual machine or a shell?", A: "No. There is no shell, no code execution and no virtual machine. Larder stores files, serves sites and runs jobs made from fixed blocks."},
		{Q: "Do I need a language model?", A: "No. Menus, commands such as “move notes.txt to Archive”, jobs, tables and sites work without one. A connected model lets you use your own words. It can only propose changes, and you confirm them."},
		{Q: "Who sees my files?", A: "Your own files are visible only to you inside the app, also not to the workspace owner. Files under Team are for everybody in the workspace. The person who runs the server can reach the disk."},
		{Q: "Why do sites need their own address?", A: "A page can contain scripts. On the address where you sign in, such a script could act in your name. Until the operator sets a second address, Larder publishes plain pages without scripts and styles."},
		{Q: "Do sites track visitors?", A: "No. Larder counts page views per day and per page. It stores no visitor addresses and sets no cookie on public sites."},
		{Q: "Is Larder the same as Zo Computer?", A: "No. It is an independent project with its own code and has no connection to Zo Computer."},
	},
	Plans: []platform.Plan{
		{Key: "free", Name: "Shelf", Blurb: "For one person and a first site.", Limits: map[string]int64{"runs": 100, "asks": 100, "seats": 2, "storage": 200, "sites": 2}, Perks: []string{"200 MB of files", "2 sites", "100 job runs a month", "2 seats"}},
		{Key: "team", Name: "Pantry", Blurb: "For families, clubs and small teams.", Price: 1200, Limits: map[string]int64{"runs": 3000, "asks": 2000, "seats": 12, "storage": 20000, "sites": 30}, Perks: []string{"20 GB of files", "30 sites", "3,000 job runs a month", "12 seats"}},
		{Key: "org", Name: "Storehouse", Blurb: "For many people on one server.", Price: 6900, Limits: map[string]int64{"runs": -1, "asks": -1, "seats": -1, "storage": -1, "sites": -1}, Perks: []string{"Files up to the size of your disk", "Unlimited sites", "Unlimited job runs", "Unlimited seats"}},
	},
	Nav: []platform.NavItem{
		{Href: "/app/files", Label: "Files", Icon: "folder", Min: "viewer"}, {Href: "/app/sites", Label: "Sites", Icon: "globe", Min: "viewer"}, {Href: "/app/tables", Label: "Tables", Icon: "list", Min: "viewer"}, {Href: "/app/jobs", Label: "Jobs", Icon: "clock", Min: "editor"}, {Href: "/app/ask", Label: "Ask", Icon: "chat", Min: "editor"}, {Href: "/app/snippets", Label: "Templates", Icon: "file", Min: "viewer"}, {Href: "/app/addresses", Label: "Addresses", Icon: "plug", Min: "viewer"},
	},
	Metrics: map[string]string{"runs": "job runs", "asks": "model messages"},
	Post: platform.Post{Title: "A folder can be enough", Summary: "Not every idea needs a big system.",
		Body: "A club needs a page with dates, a form for registrations and a list of who has paid. That is one page, one form and one table.\n\nBegin with the table, because it shows what you really want to know. Each column becomes a question in the form. If you cannot say what you will do with an answer, do not ask for it.\n\nIn Larder the page lives in a folder and the answers land in a table. Copy the folder and you have next year's version."},
	About:     []string{"Most people do not need a server. They need a place where a folder can become a page, a page can ask a question, and the answers land in a table.", "Larder is that place. It is one program with one data folder that you can copy, move and switch off."},
	DocsIntro: "Read and write team files, and add rows to team tables, from your own programs.",
}
