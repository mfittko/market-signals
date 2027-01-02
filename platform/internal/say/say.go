// Package say formats the English Go texts of the api in the language of the installation. The English format is
// the key in the catalogue, and numeric verbs use the decimal and grouping separators of the language.
package say

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/mfittko/market-signals/platform/web/lib/texts"
)

// sprintf keeps go vet from treating Format as a printf wrapper, whose dynamic catalogue keys it would refuse.
var sprintf = fmt.Sprintf

var catalogue map[string][]string

func init() {
	_ = json.Unmarshal(texts.API, &catalogue)
}

// Language returns the stored language when it is es, de or fr. Every other value, and a missing key, means English.
func Language(values map[string]any) string {
	s, _ := values["language"].(string)
	switch s {
	case "es", "de", "fr":
		return s
	}
	return ""
}

// OptionalLanguage returns the first optional language value, or the empty string when none is passed.
func OptionalLanguage(lang ...string) string {
	if len(lang) > 0 {
		return lang[0]
	}
	return ""
}

type token struct {
	spec    string
	verb    byte
	literal bool
}

type piece struct {
	text string
	tok  *token
}

// parse splits a Go format string into literal text and directives. It refuses forms it does not localize, such as
// star widths or explicit argument indexes, so Format can fall back to the English text.
func parse(format string) ([]piece, bool) {
	var out []piece
	for i := 0; i < len(format); {
		j := strings.IndexByte(format[i:], '%')
		if j < 0 {
			out = append(out, piece{text: format[i:]})
			break
		}
		start := i + j
		if start > i {
			out = append(out, piece{text: format[i:start]})
		}
		if start+1 >= len(format) {
			return nil, false
		}
		if format[start+1] == '%' {
			out = append(out, piece{tok: &token{spec: "%%", literal: true}})
			i = start + 2
			continue
		}
		k := start + 1
		for k < len(format) && strings.IndexByte("+-# 0", format[k]) >= 0 {
			k++
		}
		for k < len(format) && format[k] >= '0' && format[k] <= '9' {
			k++
		}
		if k < len(format) && format[k] == '*' {
			return nil, false
		}
		if k < len(format) && format[k] == '.' {
			k++
			for k < len(format) && format[k] >= '0' && format[k] <= '9' {
				k++
			}
			if k < len(format) && format[k] == '*' {
				return nil, false
			}
		}
		if k >= len(format) || format[k] == '[' {
			return nil, false
		}
		verb := format[k]
		if !((verb >= 'a' && verb <= 'z') || (verb >= 'A' && verb <= 'Z')) {
			return nil, false
		}
		out = append(out, piece{tok: &token{spec: format[start : k+1], verb: verb}})
		i = k + 1
	}
	return out, true
}

func tokensOf(pieces []piece) []string {
	var out []string
	for _, p := range pieces {
		if p.tok != nil {
			out = append(out, p.tok.spec)
		}
	}
	return out
}

func numericVerb(verb byte) bool {
	switch verb {
	case 'd', 'f', 'F', 'e', 'E', 'g', 'G':
		return true
	}
	return false
}

// Format writes format with the arguments in the language of lang. An empty or unknown language returns the English
// fmt.Sprintf bytes. A missing or incomplete entry, or any failed check, also returns the English bytes and never
// panics.
func Format(lang, format string, args ...any) string {
	if lang != "es" && lang != "de" && lang != "fr" {
		return sprintf(format, args...)
	}
	tr, ok := catalogue[format]
	if !ok || len(tr) != 3 {
		return sprintf(format, args...)
	}
	text := tr[map[string]int{"es": 0, "de": 1, "fr": 2}[lang]]
	if strings.TrimSpace(text) == "" {
		return sprintf(format, args...)
	}
	keyPieces, okKey := parse(format)
	transPieces, okTr := parse(text)
	if !okKey || !okTr {
		return sprintf(format, args...)
	}
	keyTokens, transTokens := tokensOf(keyPieces), tokensOf(transPieces)
	if len(keyTokens) != len(transTokens) {
		return sprintf(format, args...)
	}
	for i := range keyTokens {
		if keyTokens[i] != transTokens[i] {
			return sprintf(format, args...)
		}
	}

	var b strings.Builder
	outArgs := make([]any, 0, len(args))
	ai := 0
	for _, p := range transPieces {
		if p.tok == nil {
			b.WriteString(p.text)
			continue
		}
		if p.tok.literal {
			b.WriteString("%%")
			continue
		}
		if ai >= len(args) {
			return sprintf(format, args...)
		}
		if numericVerb(p.tok.verb) {
			value, ok := localizeArg(p.tok.spec, args[ai], lang)
			if !ok {
				return sprintf(format, args...)
			}
			b.WriteString("%s")
			outArgs = append(outArgs, value)
		} else {
			b.WriteString(p.tok.spec)
			outArgs = append(outArgs, args[ai])
		}
		ai++
	}
	if ai != len(args) {
		return sprintf(format, args...)
	}
	return sprintf(b.String(), outArgs...)
}

func localizeArg(spec string, arg any, lang string) (string, bool) {
	switch reflect.ValueOf(arg).Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
	default:
		return "", false
	}
	s := sprintf(spec, arg)
	if strings.Contains(s, "%!") {
		return "", false
	}
	return localizeNumber(s, lang), true
}

func localizeNumber(s, lang string) string {
	mant, exp := s, ""
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		mant, exp = s[:i], s[i:]
	}
	sign := ""
	if len(mant) > 0 && (mant[0] == '+' || mant[0] == '-' || mant[0] == ' ') {
		sign, mant = mant[:1], mant[1:]
	}
	intPart, frac := mant, ""
	if i := strings.IndexByte(mant, '.'); i >= 0 {
		intPart, frac = mant[:i], mant[i+1:]
	}
	intPart = groupDigits(intPart, lang)
	if frac != "" {
		return sign + intPart + "," + frac + exp
	}
	return sign + intPart + exp
}

func groupDigits(s, lang string) string {
	if len(s) <= 3 || strings.HasPrefix(s, "0") {
		return s
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return s
		}
	}
	sep := "."
	if lang == "fr" {
		sep = "\u202f"
	}
	var b strings.Builder
	first := len(s) % 3
	if first == 0 {
		first = 3
	}
	b.WriteString(s[:first])
	for i := first; i < len(s); i += 3 {
		b.WriteString(sep)
		b.WriteString(s[i : i+3])
	}
	return b.String()
}
