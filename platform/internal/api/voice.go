package api

import (
	"slices"
	"strings"
	"unicode"
)

// voiceLanguage is the language of an answer with its voice.
type voiceLanguage struct{ name, voice string }

var (
	english = voiceLanguage{"English", "Dennis"}
	german  = voiceLanguage{"German", "Johanna"}

	englishWords = strings.Fields("the is are and how what where when which please yes no open show switch from of to for my me you it can do does did why")
	germanWords  = strings.Fields("der die das den dem und ist sind wie wo wann welche bitte ja nein aus ein eine einen mir ich nicht von mit auf bis steht zeig zeige schalte mach warum")
)

// languageOf returns the language of a question, or the one before when the text does not show it.
func languageOf(text string, before voiceLanguage) voiceLanguage {
	text = strings.ToLower(text)
	if strings.ContainsAny(text, "äöüß") {
		return german
	}
	score := 0
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) }) {
		if slices.Contains(germanWords, word) {
			score++
		}
		if slices.Contains(englishWords, word) {
			score--
		}
	}
	switch {
	case score > 0:
		return german
	case score < 0:
		return english
	}
	return before
}
