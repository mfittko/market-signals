package news

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The feed parser is a port of the Node regex parser. encoding/xml decodes links and CDATA differently, and a
// different url would store a second copy of every article imported from Node.

var (
	// The two alternatives stand in for the Node backreference: an item ends at </item>, an entry at </entry>.
	itemRe = regexp.MustCompile(`(?is)<item\b[^>]*>(.*?)</item>|<entry\b[^>]*>(.*?)</entry>`)
	linkRe = regexp.MustCompile(`(?i)<link\b[^>]*\bhref=["']([^"']+)["'][^>]*/?>`)
	tagRes = func() map[string]*regexp.Regexp {
		m := map[string]*regexp.Regexp{}
		for _, n := range []string{"title", "link", "pubDate", "published", "updated", "description", "summary", "content"} {
			m[n] = regexp.MustCompile(`(?is)<` + n + `\b[^>]*>(.*?)</` + n + `>`)
		}
		return m
	}()
	// zones are the zone names the Node date parser reads, in hours east of UTC.
	zones = map[string]int{"GMT": 0, "UT": 0, "UTC": 0, "Z": 0, "EST": -5, "EDT": -4, "CST": -6, "CDT": -5, "MST": -7, "MDT": -6, "PST": -8, "PDT": -7}
)

// firstTag returns the trimmed text of the first named tag that has any, or "".
func firstTag(block string, names ...string) string {
	for _, n := range names {
		if m := tagRes[n].FindStringSubmatch(block); m != nil {
			if v := jsTrim(m[1]); v != "" {
				return v
			}
		}
	}
	return ""
}

// rssItems parses the RSS items and Atom entries of a feed. Entities in the link stay as written, as in Node.
func rssItems(source, xml string) []Item {
	var items []Item
	for _, m := range itemRe.FindAllStringSubmatch(xml, -1) {
		block := m[1] + m[2]
		link := firstTag(block, "link")
		if h := linkRe.FindStringSubmatch(block); h != nil {
			link = h[1]
		}
		summary := stripTags(firstTag(block, "description", "summary", "content"))
		if r := []rune(summary); len(r) > 500 {
			summary = string(r[:500])
		}
		title := jsTrim(decodeEntities(firstTag(block, "title")))
		items = append(items, Item{Source: source, Title: title, Time: parseTime(firstTag(block, "pubDate", "published", "updated")),
			Summary: summary, URL: jsTrim(link), Escalation: Escalates(title, summary, nil)})
	}
	return items
}

// gdeltItems reads a GDELT DOC artlist reply. It reads the fields one by one, as Node does, so one odd article does not
// lose the reply: a url, title or seendate that is not a string reads as "", and a reply without an articles list has
// no items. A tone stays NULL unless it is a number or a numeric string; Node reads a JSON null tone as 0.
// shortcut: the string tone is read by ParseFloat, which differs from Node Number() on "" (Node 0) and hex; upgrade if
// GDELT ever sends tones as strings.
func gdeltItems(body []byte) ([]Item, error) {
	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	root, _ := doc.(map[string]any)
	articles, _ := root["articles"].([]any)
	items := make([]Item, 0, len(articles))
	for _, v := range articles {
		a, _ := v.(map[string]any)
		str := func(k string) string { s, _ := a[k].(string); return s }
		it := Item{Source: "gdelt", Title: str("title"), Time: parseTime(str("seendate")), URL: str("url")}
		tone, ok := a["tone"].(float64)
		if s, isStr := a["tone"].(string); isStr {
			var err error
			tone, err = strconv.ParseFloat(jsTrim(s), 64)
			ok = err == nil && !math.IsInf(tone, 0) && !math.IsNaN(tone)
		}
		if ok {
			it.Tone = &tone
		}
		if themes, ok := a["themes"].(string); ok {
			it.Themes = []string{}
			for _, th := range strings.Split(themes, ";") {
				if th = jsTrim(th); th != "" {
					it.Themes = append(it.Themes, th)
				}
			}
		}
		it.Escalation = Escalates(it.Title, "", it.Tone)
		items = append(items, it)
	}
	return items, nil
}

// parseTime reads the feed time forms the Node date parser reads: RFC 3339, the GDELT form, and RFC 1123 with or
// without the weekday, a one- or two-digit day and a numeric zone or a known zone name. Anything else is the zero
// time, stored as NULL. A time whose UTC year is outside 0000-9999 is the zero time too: the news.time CHECK refuses
// it and would roll back the whole Store batch. Node stores the extended-year string.
// shortcut: Date.parse also reads RFC 1123 without seconds, with a "+00:00" offset, with a full weekday name or a
// lowercase zone name, and a date-only ISO date; Go stores those as undated. Upgrade when a polled feed sends one.
func parseTime(s string) time.Time {
	storable := func(t time.Time) time.Time {
		if y := t.UTC().Year(); y < 0 || y > 9999 {
			return time.Time{}
		}
		return t.Truncate(time.Millisecond)
	}
	rfc1123 := []string{"Mon, 2 Jan 2006 15:04:05", "2 Jan 2006 15:04:05"}
	for _, layout := range []string{time.RFC3339, "20060102T150405Z", rfc1123[0] + " -0700", rfc1123[1] + " -0700"} {
		if t, err := time.Parse(layout, s); err == nil {
			return storable(t)
		}
	}
	if i := strings.LastIndexByte(s, ' '); i > 0 {
		if h, ok := zones[s[i+1:]]; ok {
			for _, layout := range rfc1123 {
				if t, err := time.ParseInLocation(layout, s[:i], time.FixedZone(s[i+1:], h*3600)); err == nil {
					return storable(t)
				}
			}
		}
	}
	return time.Time{}
}
