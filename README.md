<p align="center"><img src="web/static/icon.svg" width="72" alt="Larder logo"></p>
<h1 align="center">Larder: Zo Computer alternative in Go</h1>
<p align="center">A self-hosted home for your files, small websites, tables with forms and scheduled jobs, steered from menus or by chat.<br>Full source code: public site, user panel, team roles, billing, support desk and admin.</p>

![Home with shelves for files, sites, tables and jobs](docs/screenshots/shelves.jpg)

## What it does

Larder keeps a person's files on your own server and turns them into useful small things: a website from a folder, a form that fills a table, a report that writes itself every Friday.

- **Files**: private and team folders, drag and drop uploads in pieces that survive a short break of the connection, previews, a text editor, 20 versions with comparison, search inside texts, trash, .zip in and out, and a storage limit per workspace
- **Sites from a folder**: Markdown or HTML, a draft to look at, releases you can go back to, and a list of what changed. Public, for people with the address, or for the workspace
- **Visit counts without tracking**: a number per page and day. No cookies, no visitor addresses
- **Tables**: typed columns, CSV in and out, a form that anybody with the address can answer, and a page that shows only the columns you choose, after your check if you like
- **Jobs from safe blocks**: read an address, take rows from a table, fill a template, write a file, send yourself a mail, publish a site. By hand, hourly, daily, on workdays, weekly or monthly. "Try it" shows what a job would do
- **Ask**: type `move all pdf files to Papers`, see the exact list of changes, confirm, and undo it if you regret it
- **REST API** for team files and team tables

There is **no shell, no code execution and no virtual machine**. Larder covers the files, sites and automations of a personal server, not the computer itself.

## Screenshots

| Files | Ask: see it first, then do it |
| --- | --- |
| ![List of folders and files](docs/screenshots/files.jpg) | ![A list of changes that waits for a yes](docs/screenshots/ask.jpg) |

| A site with releases and visits | A job made of blocks |
| --- | --- |
| ![Site settings, draft and page views](docs/screenshots/site.jpg) | ![Four connected steps and a schedule](docs/screenshots/job.jpg) |

| Table | Form and public page |
| --- | --- |
| ![Answers in a table](docs/screenshots/table.jpg) | ![Choosing questions and visible columns](docs/screenshots/share.jpg) |

| Versions | A published demo site |
| --- | --- |
| ![Comparing two versions of a text](docs/screenshots/versions.jpg) | ![A garden website made from a folder](docs/screenshots/garden.jpg) |

| Public site | Mobile |
| --- | --- |
| ![Home page](docs/screenshots/home.jpg) | <img src="docs/screenshots/mobile.jpg" width="260" alt="Files on a phone"> |

The names and numbers in the demo workspace are samples, and the screenshots were taken without a language model.

## How uploaded pages are kept apart

A page that somebody uploads can contain any script. Larder never shows such a page at the address where people sign in.

- Sites are served from a separate host name, `SITE_URL`. That host answers only reading requests and has no sign-in, no panel and no API
- The session cookie belongs to the panel host alone. Requests that come from a site and try to change something are refused
- Without `SITE_URL`, pages with scripts, styles or forms are not published. The app offers plain pages, rebuilt from a short list of allowed tags
- In the panel, HTML and SVG files are never displayed as they are. You see their text, or download them
- Private sites have a random address of 128 bits. Drafts and workspace sites open through a personal pass that ends after 12 hours
- An administrator can take a site down, and its owner reads the reason
- Archives with links, devices, paths outside the folder, too many entries or extreme compression are refused

## Business features in every workspace

| Area | What is included |
| --- | --- |
| Public site | Home, features, pricing, about, FAQ, blog, contact, status, API docs, terms, privacy, sitemap |
| Accounts | Sign-up, sign-in, password reset, device list, rate limits |
| Teams | Several workspaces per user, email invitations, seat limits |
| Billing | Plans with enforced limits, invoices, manual payment approval, Stripe Checkout with signed webhooks |
| Support | Ticket threads between customers and staff |
| API | REST API, scoped keys (read-only or read and write), 120 requests a minute per key |
| Data | Search in files and tables, CSV import and export, folders as .zip |
| Administration | Users, workspaces, invoices, support desk, messages, blog, email log, audit log, settings |
| Live updates | Notifications over server-sent events |

## Roles

| Role | Access |
| --- | --- |
| Owner | Everything in the workspace, including plan and payments |
| Manager | Team, API keys, model connection, saved addresses, activity log, pausing public sites of the workspace |
| Editor | Own files, team files, sites, forms, jobs and Ask |
| Viewer | Own private files and tables. Reads team files and tables |
| Support (platform) | Users and workspaces (read), tickets, contact messages, list of published sites |
| Administrator (platform) | The whole installation, including taking sites down |

Owners, managers and platform staff cannot open private files in the app. Owners see how much room each person uses. Whoever runs the server can read its disk, because files are not encrypted there.

## Quick start

You need Go 1.27 or newer, or Docker.

```bash
git clone https://github.com/imranbru99/zo-computer-alternative-source-code.git
cd zo-computer-alternative-source-code
go run . -demo
```

Open http://127.0.0.1:8080 and sign in with `owner@demo.test` and `demo-pass-2026`. The same password works for `admin@`, `support@`, `manager@`, `editor@` and `viewer@demo.test`. The `-demo` flag is for local testing only.

### Production

```bash
cp .env.example .env
# set BASE_URL, ADMIN_EMAIL and ADMIN_PASSWORD in .env
docker compose up -d --build
```

Put a reverse proxy with HTTPS in front of port 8080 and set `TRUST_PROXY=true`. The proxy must pass the original `Host` header and accept request bodies of 6 MB. Back up the `data` volume: it holds the files, the database and the encryption key.

### An address for sites

Pages with scripts are published only when sites have a host name of their own. Set `SITE_URL` in `.env`:

| `SITE_URL` | Result |
| --- | --- |
| `https://*.my-pages.net` | Recommended. Each site has its own name on a domain that is not used for anything else |
| `https://*.pages.example.com` | Works. Each page is also put into a browser sandbox when the domain is shared with the panel |
| `https://my-pages.net` | One host, one path per site. Each page is put into a browser sandbox, so cookies and local storage do not work there |
| empty | Plain pages only: text, links and pictures, without scripts, styles and forms |

The wildcard form needs a DNS record and a certificate for all names. Point both hosts at the same port.

## Connecting a language model

Larder works without a model: files, sites, tables, jobs and the typed commands need none. With a model, **Ask** also understands free sentences. The model can list, search and read what the person may read, and it can propose changes. It cannot carry them out. Passages that it reads are sent to the endpoint you choose. Any endpoint in the OpenAI chat format with tool calls works, such as OpenAI, OpenRouter, Ollama or vLLM.

Set it for the whole server with `LLM_BASE_URL`, `LLM_API_KEY` and `LLM_MODEL`, or per workspace under **Settings**. Keys are stored encrypted with AES-GCM.

To let workspaces use a model on a private address, set `ALLOW_PRIVATE_NETWORK=true`. It is off by default so that users cannot reach your internal network.

## Technology

- Go with the standard library HTTP server, router and templates
- SQLite in WAL mode through a pure Go driver, so there is no CGO and no separate database
- Server-rendered pages with a small amount of plain JavaScript, no front-end build step
- One binary with every template and asset embedded
- PBKDF2 password hashing, cross-origin request protection, content security policy, private-address blocking for outgoing requests

```
main.go              start-up and shutdown
internal/platform    accounts, roles, billing, support, administration, module engine
internal/agent       model client and network safety
internal/app         files, sites, tables, jobs, Ask
web                  templates, styles, scripts
```

Run the checks with `go vet ./... && go test ./...`.

## Known limits

- There is no shell, no code execution and no virtual machine. If you want to run programs on a server, this is not the right tool.
- A file can have 100 MB. Text can be edited up to 1 MB. The newest 20 versions are kept, and the trash is emptied after 30 days.
- Search reads names and the first 200 KB of text files. It does not read inside PDF, Office or picture files, and there are no thumbnails.
- There is no sync program for the desktop and no WebDAV. Two people cannot type in one text at the same time: the later one is warned and keeps the text.
- Sites are static. Scripts on them cannot load from or send to other servers, and forms on them have nowhere to post to. Use a table form instead.
- Forms are protected by a hidden field, a minimum time and limits per address. There is no captcha.
- Files are not checked for viruses. Taking a site down does not stop its owner from publishing the folder again: suspend the account for that.
- Jobs send mail only to their owner, and need mail settings on the server.

- One server process per database. SQLite suits small and medium teams, not multi-server clusters.
- Paid plans last one month and are renewed by a new payment. There is no automatic card renewal.
- The Docker files are provided as a starting point and were not run in the release checks.
- Stripe and email need your own accounts and keys. Test them with your credentials before launch.
- The terms and privacy pages are templates and need legal review.

## License

[MIT](LICENSE)

## Notice

This is an independent project. It is not affiliated with, endorsed by or connected to Zo Computer, and contains none of its code. Zo Computer is a name of its owners and is used here only to describe the kind of product.

## Contact

Built and maintained by **Imran Ahmed**. For custom development, installation, integrations or a tailored version of this project:

- Contact: https://imrandev.bd/contact
- Website: https://imrandev.bd
- GitHub: https://github.com/imranbru99
