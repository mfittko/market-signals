package news

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
)

// The text rules are ports of the Node sentinel news functions, because the url and the title decide which rows
// count as one article.

var (
	cdataRe   = regexp.MustCompile(`(?s)<!\[CDATA\[(.*?)\]\]>`)
	decRe     = regexp.MustCompile(`&#(\d+);`)
	hexRe     = regexp.MustCompile(`&#x([0-9a-fA-F]+);`)
	namedRe   = regexp.MustCompile(`&([a-z]+);`)
	tagRe     = regexp.MustCompile(`<[^>]+>`)
	nonWordRe = regexp.MustCompile(`[^a-z0-9]+`)
	boundRe   = map[string]*regexp.Regexp{"war": regexp.MustCompile(`\bwar\b`), "strike": regexp.MustCompile(`\bstrike\b`)}
	named     = map[string]string{"amp": "&", "lt": "<", "gt": ">", "quot": `"`, "apos": "'", "nbsp": " "}
	lexicon   = []string{"attack", "strike", "sanction", "embargo", "hormuz", "tanker", "missile", "drone", "escalat", "war", "opec cut", "supply disruption"}
)

// isJSSpace is the JavaScript \s and trim set: unicode.IsSpace without U+0085, plus U+FEFF.
func isJSSpace(r rune) bool { return r == 0xFEFF || (r != 0x85 && unicode.IsSpace(r)) }

func jsTrim(s string) string { return strings.TrimFunc(s, isJSSpace) }

func codePoint(s string, base int) string {
	n, err := strconv.ParseUint(s, base, 32)
	if err != nil {
		return string(unicode.ReplacementChar)
	}
	return string(rune(n))
}

// decodeEntities unwraps CDATA and decodes numeric entities and the six named ones, in the Node order.
func decodeEntities(s string) string {
	s = cdataRe.ReplaceAllString(s, "$1")
	s = decRe.ReplaceAllStringFunc(s, func(m string) string { return codePoint(m[2:len(m)-1], 10) })
	s = hexRe.ReplaceAllStringFunc(s, func(m string) string { return codePoint(m[3:len(m)-1], 16) })
	return namedRe.ReplaceAllStringFunc(s, func(m string) string {
		if v, ok := named[m[1:len(m)-1]]; ok {
			return v
		}
		return m
	})
}

// stripTags decodes before and after removing tags, since feeds entity-encode their HTML, then collapses whitespace.
func stripTags(html string) string {
	text := decodeEntities(tagRe.ReplaceAllString(decodeEntities(html), " "))
	return strings.Join(strings.FieldsFunc(text, isJSSpace), " ")
}

// Escalates reports whether a headline reads as an escalation: a tone below -5 or a lexicon term in the title or
// summary. war and strike match whole words only.
func Escalates(title, summary string, tone *float64) bool {
	if tone != nil && *tone < -5 {
		return true
	}
	text := strings.ToLower(title + " " + summary)
	for _, term := range lexicon {
		if re, ok := boundRe[term]; ok {
			if re.MatchString(text) {
				return true
			}
		} else if strings.Contains(text, term) {
			return true
		}
	}
	return false
}

// normTitle drops a trailing " - Publisher" and keeps lowercase letters and digits, so one story from two feeds
// dedupes.
func normTitle(t string) string {
	if i := strings.LastIndex(t, " - "); i >= 0 {
		suffix := jsTrim(t[i+3:])
		if n := len(utf16.Encode([]rune(suffix))); n > 0 && n <= 30 && len(strings.FieldsFunc(suffix, isJSSpace)) <= 4 &&
			!strings.ContainsAny(suffix, ".!?:;") {
			t = t[:i]
		}
	}
	return strings.TrimSpace(nonWordRe.ReplaceAllString(strings.ToLower(t), " "))
}
