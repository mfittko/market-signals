package api

import "testing"

func TestLanguageOf(t *testing.T) {
	for text, want := range map[string][2]voiceLanguage{ // after an English and after a German answer
		"Wie steht WTI gerade, und wie weit ist es bis zweiundachtzig Dollar?": {german, german},
		"Und was machen Gold, Silber und der Nasdaq hundert?":                  {german, german},
		"Öffne bitte das Portfolio.":                                           {german, german},
		"Schalte den Bot für den Nasdaq hundert aus.":                          {german, german},
		"Ja, bestätige das.":                                                   {german, german},
		"How far is the euro from one point one zero?":                         {english, english},
		"Open the alerts page, please.":                                        {english, english},
		"Stop. What is the price of gold?":                                     {english, english},
		"Why did gold fall?":                                                   {english, english},
		"Did gold fall?":                                                       {english, english},
		"Warum steigt Gold?":                                                   {german, german},
		"Was gold higher yesterday?":                                           {english, german},
		"WTI?":                                                                 {english, german},
		"Stop":                                                                 {english, german},
	} {
		if got := [2]voiceLanguage{languageOf(text, english), languageOf(text, german)}; got != want {
			t.Errorf("%s: %v, want %v", text, got, want)
		}
	}
}
