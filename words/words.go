// Package words is the plugin's text in other languages. The panels import
// it, so an app only turns a language on: panel.Locales("en", "ar").
//
// lang/<locale>.json holds the text of screens, messages and errors by its
// English, as gofilament's RegisterWords reads it,
// and app/<locale>.json the words of the Flutter screens.
package words

import (
	"embed"

	"github.com/golaravel/gofilament/pkg/filament"
)

//go:embed lang/*.json app/*.json
var lang embed.FS

func init() {
	filament.RegisterWords(lang, "lang")
	filament.RegisterAppWords(lang, "app")
}
