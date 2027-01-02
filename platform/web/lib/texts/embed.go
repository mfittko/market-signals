// Package texts embeds the catalogue of api texts for the Go producers and the console.
package texts

import _ "embed"

// API holds api.json, the Spanish, German and French texts keyed by the English Go format.
//
//go:embed api.json
var API []byte
