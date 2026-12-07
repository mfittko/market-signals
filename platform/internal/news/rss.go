package news

import (
	"encoding/json"
	"regexp"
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

// gdeltItems reads a GDELT DOC artlist reply. A tone that is not a number stays NULL.
func gdeltItems(body []byte) ([]Item, error) {
	var doc struct {
		Articles []struct {
			URL, Title, Seendate string
			Tone, Themes         any
		}
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	items := make([]Item, 0, len(doc.Articles))
	for _, a := range doc.Articles {
		it := Item{Source: "gdelt", Title: a.Title, Time: parseTime(a.Seendate), URL: a.URL}
		if tone, ok := a.Tone.(float64); ok {
			it.Tone = &tone
		}
		if themes, ok := a.Themes.(string); ok {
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

// parseTime reads the feed time forms the Node date parser reads: RFC 3339, the GDELT form, and RFC 1123 with a
// one- or two-digit day and a numeric zone or a known zone name. Anything else is the zero time, stored as NULL.
func parseTime(s string) time.Time {
	for _, layout := range []string{time.RFC3339, "20060102T150405Z", "Mon, 2 Jan 2006 15:04:05 -0700"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Truncate(time.Millisecond)
		}
	}
	if i := strings.LastIndexByte(s, ' '); i > 0 {
		if h, ok := zones[s[i+1:]]; ok {
			if t, err := time.ParseInLocation("Mon, 2 Jan 2006 15:04:05", s[:i], time.FixedZone(s[i+1:], h*3600)); err == nil {
				return t.Truncate(time.Millisecond)
			}
		}
	}
	return time.Time{}
}
