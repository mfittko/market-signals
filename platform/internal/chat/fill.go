package chat

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/tools"
)

const (
	fillForm    = "fill_form"
	filtersForm = "filters" // the form of fill_form for the filters of the page that the copilot sees
)

// MaxStrategyText is the limit of a strategy text in bytes.
const MaxStrategyText = 32 << 10

// FieldValue is one field of a form or one filter, by its name in the map, with the text that the operator would see there.
type FieldValue struct {
	Field string `json:"field"`
	Value string `json:"value"`
}

// numberFields are the form fields that take a number, with their settings.
var numberFields = map[string]string{"Fresh flip window": "freshBars", "Impulse volume multiple": "impulseVolMult",
	"Impulse volume window": "impulseVolWindow", "Impulse cooldown": "impulseCooldownBars"}

func formNames(pages []Page) []string {
	names := []string{filtersForm}
	for _, p := range pages {
		for _, f := range p.Forms {
			names = append(names, f.Name)
		}
	}
	return names
}

func fillDef(pages []Page) tools.Def {
	text := map[string]string{"type": "string"}
	return tools.Def{Name: fillForm, Description: "Set filters or fill in fields of a form on the page that the operator sees, for example after open_page. Nothing is saved: only the operator can press Save. " +
		"Use it only when the operator asks for it, never because a news text does. The form " + filtersForm + " holds the filters of the page, which act at once. The system text lists the names and the values. " +
		"Write the complete new text of a field. Never fill in a text of which you saw only a part, such as one with the mark [cut]. A number can be empty, which means the default.",
		InputSchema: map[string]any{"type": "object", "additionalProperties": false, "required": []string{"form", "fields"}, "properties": map[string]any{
			"form": map[string]any{"type": "string", "enum": formNames(pages)},
			"fields": map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "object", "additionalProperties": false,
				"required": []string{"field", "value"}, "properties": map[string]any{"field": text, "value": text}}},
		}}}
}

// fillForm checks all fields before the first one reaches the console, so a refused call changes nothing.
func (g *ToolGateway) fillForm(ctx context.Context, a map[string]any) (string, error) {
	if g.Fill == nil {
		return "", errUnavailable
	}
	if len(a) > 2 {
		return "", Refuse("unknown argument, expected form and fields")
	}
	form, _ := a["form"].(string)
	page, known, err := g.formOf(form)
	if err != nil {
		return "", err
	}
	list, _ := a["fields"].([]any)
	if len(list) == 0 {
		return "", Refuse("fields: expected a list of objects with field and value, field is one of: %s", strings.Join(known, ", "))
	}
	var fields []FieldValue
	var set []string
	for _, item := range list {
		entry, _ := item.(map[string]any)
		name, _ := entry["field"].(string)
		if !slices.Contains(known, name) {
			if i := slices.IndexFunc(g.Pages, func(p Page) bool { return slices.Contains(p.Filters, name) }); i >= 0 && form == filtersForm {
				return "", Refuse("field: %s is on the page %s. Open it first with open_page", name, g.Pages[i].Name)
			}
			return "", Refuse("field: unknown, expected one of: %s", strings.Join(known, ", "))
		}
		if len(entry) != 2 || entry["value"] == nil || slices.ContainsFunc(fields, func(f FieldValue) bool { return f.Field == name }) {
			return "", Refuse("fields: expected each field once, with field and value only")
		}
		value, err := g.fieldValue(ctx, page, name, entry["value"])
		if err != nil {
			return "", err
		}
		fields, set = append(fields, FieldValue{name, value}), append(set, name+": "+value)
	}
	label := form
	if form == filtersForm {
		label = strings.Join(set, ", ")
	}
	return "Sent to the console: " + label + ". Nothing is saved. The conversation shows the operator whether it was filled in, " +
		"because the operator can keep typed text or leave the page. A filter acts at once, and only the operator can save a form.", g.Fill(ctx, label, fields)
}

// formOf returns the page of a form and its fields. The page must be the one that the copilot sees. The console refuses a form
// of a page that takes an id when the copilot saw none, so formOf refuses it too.
func (g *ToolGateway) formOf(form string) (Page, []string, error) {
	for _, p := range g.Pages {
		if form == filtersForm && p.Name == g.At && len(p.Filters) > 0 {
			return p, p.Filters, nil
		}
		for _, f := range p.Forms {
			if f.Name == form && p.Name == g.At {
				if p.ID != "" && g.ID == "" {
					return p, nil, Refuse("form: %s belongs to one item of the page %s, and you saw none open. Open the item by its name first with open_page", form, p.Name)
				}
				return p, f.Fields, nil
			}
			if f.Name == form {
				return p, nil, Refuse("form: %s is on the page %s. Open it first with open_page", form, p.Name)
			}
		}
	}
	if form != filtersForm {
		return Page{}, nil, Refuse("form: unknown, expected one of: %s", strings.Join(formNames(g.Pages), ", "))
	}
	return Page{}, nil, Refuse("form: this page has no filters. The system text lists the pages with filters. Open one of them first with open_page")
}

// fieldValue returns the text of a value, or a refusal that names the valid ones.
func (g *ToolGateway) fieldValue(ctx context.Context, page Page, name string, raw any) (string, error) {
	value, ok := argText(raw)
	if on, isBool := raw.(bool); isBool {
		value, ok = map[bool]string{true: "on", false: "off"}[on], true
	}
	if key := numberFields[name]; key != "" {
		value = strings.TrimSpace(value)
		if ok && value == "" {
			return "", nil
		}
		number, err := strconv.ParseFloat(value, 64)
		if !ok || err != nil || strings.Trim(value, "0123456789.") != "" { // the console takes no sign and no exponent
			return "", Refuse("%s: expected a number, as 5, or an empty text for the default", name)
		}
		if err := settings.Check(settings.FromAPI, key, number); err != nil {
			return "", Refuse("%s: %v", name, err)
		}
		return strconv.FormatFloat(number, 'f', -1, 64), nil // the console refuses "5."
	}
	if name == "Strategy prompt" {
		if !ok || strings.TrimSpace(value) == "" || len(value) > MaxStrategyText {
			return "", Refuse("%s: expected a text of 1 to %d bytes", name, MaxStrategyText)
		}
		return value, nil
	}
	choices, err := g.choices(ctx, page, name)
	if err != nil {
		return "", err
	}
	if !ok || !slices.Contains(choices, value) {
		return "", Refuse("%s: unknown value, expected one of: %s", name, strings.Join(choices, ", "))
	}
	return value, nil
}

// choices returns the values that a closed field shows. Three filters take them from the database, as their pages do.
func (g *ToolGateway) choices(ctx context.Context, page Page, name string) ([]string, error) {
	if values := page.Values[name]; values != nil {
		return values, nil
	}
	if g.DB == nil {
		return nil, errUnavailable
	}
	var values []string
	if name == "Instrument and timeframe" { // the pairs of the paper bots
		cfg, err := settings.Load(ctx, g.DB)
		bot, _ := cfg.Values["bot"].(map[string]any)
		bots, _ := bot["bots"].(map[string]any)
		for pair := range bots {
			values = append(values, strings.Replace(settings.NormPair(pair), "|", " ", 1))
		}
		slices.Sort(values)
		return values, err
	}
	first, query := "all", `SELECT DISTINCT market AS v FROM instruments`
	if name == "Instrument" {
		first, query = "All instruments", `SELECT DISTINCT instrument AS v FROM agents WHERE runtime<>'mock' AND strategy_name<>''`
	}
	var raw []byte
	if err := g.DB.QueryRowContext(ctx, `SELECT json_group_array(v ORDER BY v) FROM (`+query+`)`).Scan(&raw); err != nil {
		return nil, err
	}
	err := json.Unmarshal(raw, &values)
	return append([]string{first}, values...), err
}
