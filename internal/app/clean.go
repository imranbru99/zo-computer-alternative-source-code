package app

import (
	"net/url"
	"path"
	"regexp"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// linker rewrites the address of a link or picture. An empty answer drops it.
type linker func(address string, picture bool) string

var allowed = map[atom.Atom]bool{atom.P: true, atom.Br: true, atom.Hr: true, atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true, atom.Ul: true, atom.Ol: true, atom.Li: true, atom.Dl: true, atom.Dt: true, atom.Dd: true, atom.B: true, atom.Strong: true, atom.I: true, atom.Em: true, atom.U: true, atom.S: true, atom.Del: true, atom.Ins: true, atom.Mark: true, atom.Small: true, atom.Sub: true, atom.Sup: true, atom.Code: true, atom.Pre: true, atom.Kbd: true, atom.Blockquote: true, atom.Q: true, atom.Cite: true, atom.Figure: true, atom.Figcaption: true, atom.Table: true, atom.Thead: true, atom.Tbody: true, atom.Tfoot: true, atom.Tr: true, atom.Th: true, atom.Td: true, atom.Caption: true, atom.A: true, atom.Img: true, atom.Div: true, atom.Section: true, atom.Article: true, atom.Time: true, atom.Abbr: true}

// silent elements are dropped together with their contents.
var silent = map[atom.Atom]bool{atom.Script: true, atom.Style: true, atom.Template: true, atom.Noscript: true, atom.Iframe: true, atom.Object: true, atom.Embed: true, atom.Applet: true, atom.Svg: true, atom.Math: true, atom.Head: true, atom.Title: true, atom.Textarea: true, atom.Select: true, atom.Button: true, atom.Input: true, atom.Video: true, atom.Audio: true, atom.Canvas: true, atom.Frameset: true, atom.Noframes: true, atom.Xmp: true, atom.Plaintext: true, atom.Noembed: true}

var digits = regexp.MustCompile(`^\d{1,2}$`)

// Clean keeps the text and the plain structure of a page. It writes new markup from a short list of
// elements and attributes instead of removing bad parts from the old one.
func Clean(page string, link linker) (body, title string) {
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		return "<p>" + html.EscapeString("This page could not be read.") + "</p>", ""
	}
	var b strings.Builder
	var walk func(n *html.Node, deep int)
	walk = func(n *html.Node, deep int) {
		if deep > 300 {
			return
		}
		kids := func() {
			for k := n.FirstChild; k != nil; k = k.NextSibling {
				walk(k, deep+1)
			}
		}
		switch {
		case n.Type == html.TextNode:
			b.WriteString(html.EscapeString(n.Data))
			return
		case n.Type == html.DocumentNode:
			kids()
			return
		case n.Type != html.ElementNode:
			return
		}
		if n.DataAtom == atom.Head {
			for k := n.FirstChild; k != nil; k = k.NextSibling {
				if k.DataAtom == atom.Title && k.FirstChild != nil && title == "" {
					title = strings.TrimSpace(k.FirstChild.Data)
				}
			}
		}
		if silent[n.DataAtom] || n.Namespace != "" {
			return
		}
		if !allowed[n.DataAtom] {
			kids()
			return
		}
		tag, attrs, seen := n.DataAtom.String(), "", map[string]bool{}
		for _, a := range n.Attr {
			v := ""
			switch k := a.Key; {
			case a.Namespace != "" || seen[k]:
				continue
			case k == "href" && n.DataAtom == atom.A:
				if v = link(a.Val, false); v == "" {
					continue
				}
				if strings.HasPrefix(v, "http") {
					attrs += ` rel="noopener noreferrer nofollow"`
				}
			case k == "src" && n.DataAtom == atom.Img:
				if v = link(a.Val, true); v == "" {
					continue
				}
			case k == "alt" || k == "title" || k == "datetime":
				v = a.Val
			case k == "id" && a.Val != "" && len(a.Val) < 100:
				v = "u-" + a.Val
			case (k == "colspan" || k == "rowspan" || k == "start") && digits.MatchString(a.Val):
				v = a.Val
			default:
				continue
			}
			seen[a.Key] = true
			attrs += " " + a.Key + `="` + html.EscapeString(v) + `"`
		}
		if n.DataAtom == atom.Img {
			if seen["src"] {
				b.WriteString("<img" + attrs + ">")
			}
			return
		}
		b.WriteString("<" + tag + attrs + ">")
		if n.DataAtom == atom.Br || n.DataAtom == atom.Hr {
			return
		}
		kids()
		b.WriteString("</" + tag + ">")
	}
	walk(doc, 0)
	return b.String(), title
}

// safeURL accepts web, mail and relative addresses and refuses everything a browser could read differently.
func safeURL(a string) (*url.URL, bool) {
	a = strings.TrimSpace(a)
	if a == "" || strings.ContainsAny(a, "\\") {
		return nil, false
	}
	for _, r := range a {
		if r < 0x20 || r == 0x7f {
			return nil, false
		}
	}
	u, err := url.Parse(a)
	if err != nil || u.User != nil {
		return nil, false
	}
	switch u.Scheme {
	case "http", "https":
		return u, u.Host != ""
	case "mailto":
		return u, true
	case "":
		return u, u.Host == "" && !strings.HasPrefix(a, "//")
	}
	return nil, false
}

// siteLinks keeps relative addresses of a page inside the folder of its site.
func siteLinks(base, page string) linker {
	return func(a string, pic bool) string {
		u, ok := safeURL(a)
		if !ok || pic && u.Scheme != "" {
			return ""
		}
		if u.Scheme != "" {
			return u.String()
		}
		if u.Path == "" && u.RawQuery == "" {
			if u.Fragment == "" {
				return ""
			}
			return (&url.URL{Fragment: "u-" + u.Fragment}).String()
		}
		p := u.Path
		if !strings.HasPrefix(p, "/") {
			p = path.Dir("/"+page) + "/" + p
		}
		dir := strings.HasSuffix(p, "/") || strings.HasSuffix(p, "/.") || strings.HasSuffix(p, "/..")
		if p = path.Clean("/" + p); dir && p != "/" {
			p += "/"
		}
		out := url.URL{Path: base + p}
		if u.Fragment != "" {
			out.Fragment = "u-" + u.Fragment
		}
		return out.String()
	}
}

// outLinks keeps only links to other websites. It is used for previews inside the panel.
func outLinks(a string, pic bool) string {
	if u, ok := safeURL(a); ok && !pic && u.Scheme != "" {
		return u.String()
	}
	return ""
}

var (
	mCode  = regexp.MustCompile("`([^`]+)`")
	mPic   = regexp.MustCompile(`!\[([^\]]*)\]\(([^\s)]+)\)`)
	mLink  = regexp.MustCompile(`\[([^\]]+)\]\(([^\s)]+)\)`)
	mBold  = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	mEm    = regexp.MustCompile(`(^|[\s(])\*([^*\s][^*]*)\*`)
	mNum   = regexp.MustCompile(`^\d+[.)] `)
	mHead  = regexp.MustCompile(`^(#{1,6}) +(.*)$`)
	mRule  = regexp.MustCompile(`^(-{3,}|\*{3,})$`)
	mTable = regexp.MustCompile(`^\|?[\s:|-]*-[\s:|-]*$`)
	mPlain = regexp.MustCompile("[#*`_\\[\\]]")
)

// Markdown turns a text file into markup. The result always passes through Clean.
func Markdown(src string, link linker) (body, title string) {
	esc := html.EscapeString
	inline := func(s string) string {
		out, parts := "", mCode.FindAllStringSubmatchIndex(s, -1)
		at, format := 0, func(x string) string {
			x = mPic.ReplaceAllString(esc(x), `<img alt="$1" src="$2">`)
			x = mLink.ReplaceAllString(x, `<a href="$2">$1</a>`)
			return mEm.ReplaceAllString(mBold.ReplaceAllString(x, "<strong>$1</strong>"), "$1<em>$2</em>")
		}
		for _, p := range parts {
			out += format(s[at:p[0]]) + "<code>" + esc(s[p[2]:p[3]]) + "</code>"
			at = p[1]
		}
		return out + format(s[at:])
	}
	cells := func(l string) []string {
		return strings.Split(strings.Trim(strings.TrimSpace(l), "|"), "|")
	}
	var b strings.Builder
	list, para, quote := "", []string{}, []string{}
	flush := func() {
		if len(para) > 0 {
			b.WriteString("<p>" + inline(strings.Join(para, " ")) + "</p>")
			para = nil
		}
		if len(quote) > 0 {
			b.WriteString("<blockquote><p>" + inline(strings.Join(quote, " ")) + "</p></blockquote>")
			quote = nil
		}
		if list != "" {
			b.WriteString("</" + list + ">")
			list = ""
		}
	}
	ls := strings.Split(strings.ReplaceAll(src, "\r", ""), "\n")
	for i := 0; i < len(ls); i++ {
		t := strings.TrimSpace(ls[i])
		item := func(k, x string) {
			if list != k {
				flush()
				list = k
				b.WriteString("<" + k + ">")
			}
			b.WriteString("<li>" + inline(x) + "</li>")
		}
		switch h := mHead.FindStringSubmatch(t); {
		case strings.HasPrefix(t, "```"):
			flush()
			b.WriteString("<pre><code>")
			for i++; i < len(ls) && !strings.HasPrefix(strings.TrimSpace(ls[i]), "```"); i++ {
				b.WriteString(esc(ls[i]) + "\n")
			}
			b.WriteString("</code></pre>")
		case t == "":
			flush()
		case h != nil:
			flush()
			if title == "" {
				title = strings.TrimSpace(mPlain.ReplaceAllString(h[2], ""))
			}
			n := string(rune('0' + len(h[1])))
			b.WriteString("<h" + n + ">" + inline(h[2]) + "</h" + n + ">")
		case mRule.MatchString(t):
			flush()
			b.WriteString("<hr>")
		case strings.HasPrefix(t, "> "):
			if len(quote) == 0 {
				flush()
			}
			quote = append(quote, t[2:])
		case strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* "):
			item("ul", t[2:])
		case mNum.MatchString(t):
			item("ol", mNum.ReplaceAllString(t, ""))
		case strings.HasPrefix(t, "|") && i+1 < len(ls) && mTable.MatchString(strings.TrimSpace(ls[i+1])) && strings.Contains(ls[i+1], "|"):
			flush()
			b.WriteString("<table><thead><tr>")
			for _, c := range cells(t) {
				b.WriteString("<th>" + inline(strings.TrimSpace(c)) + "</th>")
			}
			b.WriteString("</tr></thead><tbody>")
			for i += 2; i < len(ls) && strings.HasPrefix(strings.TrimSpace(ls[i]), "|"); i++ {
				b.WriteString("<tr>")
				for _, c := range cells(ls[i]) {
					b.WriteString("<td>" + inline(strings.TrimSpace(c)) + "</td>")
				}
				b.WriteString("</tr>")
			}
			i--
			b.WriteString("</tbody></table>")
		default:
			if len(para) == 0 {
				flush()
			}
			para = append(para, t)
		}
	}
	flush()
	body, _ = Clean(b.String(), link)
	return body, title
}
