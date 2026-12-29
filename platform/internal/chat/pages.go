package chat

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"slices"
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
	Actions []string `json:"actions,omitempty"` // the names of draft tools and of actions of run_action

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

// RunActions is the closed list of run_action: each action of the pages that is no draft tool.
func RunActions(pages []Page) (names []string) {
	for _, p := range pages {
		for _, name := range p.Actions {
			if !isDraft(name) && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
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
		"actions are what you can do for the subject of the page, from every page. Each is a tool that only makes a draft or a card, or else an action of run_action. " +
		"switch_alert_rule changes the platform at once and shows the operator a button Undo. draft_alert_rule, delete_alert_rule, save_memory, switch_bot for a paper bot, switch_pair_messages for the flip and impulse messages of a pair, activate_strategy and start_check for one run of an agent only show a card: nothing is done before the operator clicks its button, and no tool result tells you about the click. " +
		"One answer can make one change, draft or proposal. fill_form stores nothing, so it does not count. " +
		"When a request can mean several alert rules, or a rule and the flip and impulse messages of a pair, ask which one before you act. " +
		"Never say that something changed when no tool result says so. " +
		"Without these tools you cannot open a page or do an action. A page can have more controls than the list names. " +
		"The page position is not in the list, and open_page cannot open it. It shows one position of an agent with its result, entry, stop, target, exit plan and events.\n" + string(list)
}
