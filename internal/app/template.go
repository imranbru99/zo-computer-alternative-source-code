package app

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A template is text with names in double braces. There are no conditions and no functions, so nothing in it can run.

var (
	nameRe = regexp.MustCompile(`\{\{([^{}]*)\}\}`)
	loopRe = regexp.MustCompile(`(?s)\{\{#rows\}\}(.*?)\{\{/rows\}\}`)
)

// data is what the steps of a job have collected.
type data struct {
	now  time.Time
	page string // text of the last address
	text string // result of the last step
	cols []col
	rows []line
}

func checkTemplate(t string) error {
	if len(t) > 100<<10 {
		return fail("A template can have 100 KB.")
	}
	rest := loopRe.ReplaceAllString(t, "")
	if strings.Contains(rest, "{{#") || strings.Contains(rest, "{{/") {
		return fail("Close {{#rows}} with {{/rows}}. Other blocks do not exist.")
	}
	for _, m := range nameRe.FindAllStringSubmatch(rest, -1) {
		n := strings.TrimSpace(m[1])
		switch n {
		case "date", "time", "weekday", "month", "year", "page", "text", "table", "count":
		default:
			if !strings.HasPrefix(n, "page.") {
				return fail("“%s” is not known. Use date, time, weekday, month, year, page, page.name, text, table, count or {{#rows}}…{{/rows}}.", n)
			}
		}
	}
	return nil
}

// fill puts the collected values into a template. Values are inserted once and never read as a template again.
func (d data) fill(t string) string {
	put := func(s string, get func(string) string) string {
		return nameRe.ReplaceAllStringFunc(s, func(m string) string { return get(strings.TrimSpace(m[2 : len(m)-2])) })
	}
	var b strings.Builder
	at := 0
	for _, m := range loopRe.FindAllStringSubmatchIndex(t, -1) {
		b.WriteString(put(t[at:m[0]], d.value))
		body := strings.TrimPrefix(t[m[2]:m[3]], "\n")
		for i, l := range d.rows {
			if b.Len() > 2*maxText {
				break
			}
			b.WriteString(put(body, func(n string) string {
				for _, k := range d.cols {
					if strings.EqualFold(k.Name, n) {
						return l.In(k)
					}
				}
				if n == "number" {
					return strconv.Itoa(i + 1)
				}
				return d.value(n)
			}))
		}
		at = m[1]
	}
	b.WriteString(put(t[at:], d.value))
	return b.String()
}

func (d data) value(n string) string {
	switch n {
	case "date":
		return d.now.Format(time.DateOnly)
	case "time":
		return d.now.Format("15:04")
	case "weekday":
		return d.now.Format("Monday")
	case "month":
		return d.now.Format("2006-01")
	case "year":
		return d.now.Format("2006")
	case "page":
		return d.page
	case "text":
		return d.text
	case "count":
		return strconv.Itoa(len(d.rows))
	case "table":
		return d.table()
	}
	if p, ok := strings.CutPrefix(n, "page."); ok {
		return pick(d.page, p)
	}
	return ""
}

func (d data) table() string {
	if len(d.cols) == 0 {
		return ""
	}
	esc := strings.NewReplacer("|", "\\|", "\n", " ").Replace
	var b strings.Builder
	for _, k := range d.cols {
		b.WriteString("| " + esc(k.Name) + " ")
	}
	b.WriteString("|\n" + strings.Repeat("| --- ", len(d.cols)) + "|\n")
	for _, l := range d.rows {
		for _, k := range d.cols {
			b.WriteString("| " + esc(l.In(k)) + " ")
		}
		b.WriteString("|\n")
	}
	return b.String()
}

// pick reads one value from a JSON text by a path such as rates.EUR or items.0.name.
func pick(text, p string) string {
	var v any
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return ""
	}
	for _, k := range strings.Split(p, ".") {
		switch x := v.(type) {
		case map[string]any:
			v = x[k]
		case []any:
			i, err := strconv.Atoi(k)
			if err != nil || i < 0 || i >= len(x) {
				return ""
			}
			v = x[i]
		default:
			return ""
		}
	}
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number, bool:
		return fmt.Sprint(x)
	}
	b, _ := json.Marshal(v)
	return string(b)
}
