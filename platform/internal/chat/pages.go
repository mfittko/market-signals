package chat

import (
	"bytes"
	_ "embed"
	"encoding/json"
)

// Page is a page of the console. The name of a filter, form or field is a visible label, the accessible name of the
// control or of its group, or a plain description, so it can be missing on the screen.
type Page struct {
	Name    string   `json:"name"`
	Title   string   `json:"title"`
	Shows   string   `json:"shows"`
	ID      string   `json:"id,omitempty"` // the form of the id that open_page takes, empty for none
	Filters []string `json:"filters,omitempty"`
	Forms   []Form   `json:"forms,omitempty"`
	Actions []string `json:"actions,omitempty"` // the names of chat tools

	// Values holds the values of a filter or a field whose closed list never changes. A tick box has "on" and "off".
	Values map[string][]string `json:"values,omitempty"`
}

type Form struct {
	Name   string   `json:"name"`
	Fields []string `json:"fields"`
}

//go:embed pages.json
var pagesJSON []byte

// Pages is the only list of the pages that open_page opens. A test of the console compares the file with the menu.
var Pages = func() (pages []Page) {
	dec := json.NewDecoder(bytes.NewReader(pagesJSON))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&pages); err != nil {
		panic("pages.json: " + err.Error())
	}
	return pages
}()

func pageNames(pages []Page) (names []string) {
	for _, p := range pages {
		names = append(names, p.Name)
	}
	return names
}

// pageText tells the model what each page shows and what can be done there. It stands in the system text, because some
// providers limit the description of a tool to 1,024 characters.
func pageText(pages []Page) string {
	list, _ := json.Marshal(pages)
	return "\nThe pages of the console follow as JSON. id is the form of the id that open_page takes, and a page without it takes none. " +
		"filters and forms are controls of the page, and values lists what some of them take. With the tool fill_form you can set a filter and fill in a form on the page that the operator sees. " +
		"You can never save a form: only the operator presses Save, so say that a filled form is not saved. Without the tool, say where the controls are. Never say that you set or filled one when no tool result says so. " +
		"The name of a control can be missing on the screen, so also say what it does. " +
		"actions are your tools for the subject of the page. They work from every page and only make a draft or a proposal. " +
		"Without these tools you cannot open a page or do an action. A page can have more controls than the list names. " +
		"The page position is not in the list, and open_page cannot open it. It shows one position of an agent with its result, entry, stop, target, exit plan and events.\n" + string(list)
}
