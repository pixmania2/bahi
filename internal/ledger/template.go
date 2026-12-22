package ledger

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"

	"github.com/pixmania2/bahi/internal/money"
)

// Template is a chart template: the accounts a new ledger starts with
// (design §6.1). It is applied once, when the ledger is created; editing a
// template file later does not change existing ledgers.
type Template struct {
	Name     string
	Accounts []AccountSpec
}

// templateFiles is compiled into the binary by the directive below, so the
// server needs no data directory at run time.
//
//go:embed templates/*.json
var templateFiles embed.FS

// templates holds every chart template by name. A bad template file is a
// build mistake, not a run-time condition, so loading panics at start-up
// (as regexp.MustCompile does); any test that imports this package catches it.
var templates = map[string]Template{
	"in-smb-trading": mustLoadTemplate("in-smb-trading"),
}

// TemplateByName returns the chart template called name.
func TemplateByName(name string) (Template, bool) {
	t, ok := templates[name]
	return t, ok
}

func mustLoadTemplate(name string) Template {
	data, err := templateFiles.ReadFile("templates/" + name + ".json")
	if err != nil {
		panic(fmt.Sprintf("ledger: template %s: %v", name, err))
	}
	t, err := parseTemplate(name, data)
	if err != nil {
		panic(fmt.Sprintf("ledger: template %s: %v", name, err))
	}
	return t
}

// parseTemplate decodes and checks one template file. Every account must
// be well-formed, codes must be unique, and every asset must be a currency
// Bahi knows, because applying a template registers missing assets and only
// a currency's scale can be looked up.
func parseTemplate(name string, data []byte) (Template, error) {
	var file struct {
		Accounts []struct {
			Code  string      `json:"code"`
			Name  string      `json:"name"`
			Type  AccountType `json:"type"`
			Asset string      `json:"asset"`
			Flags []string    `json:"flags"`
		} `json:"accounts"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		return Template{}, err
	}

	t := Template{Name: name}
	seen := map[string]bool{}
	for _, a := range file.Accounts {
		spec := AccountSpec{Code: a.Code, Name: a.Name, Type: a.Type, Asset: a.Asset}
		for _, f := range a.Flags {
			bit, ok := ParseFlag(f)
			if !ok {
				return Template{}, fmt.Errorf("account %q: unknown flag %q", a.Code, f)
			}
			spec.Flags |= bit
		}
		if problems := spec.Check(); len(problems) > 0 {
			return Template{}, fmt.Errorf("account %q: %s %s", a.Code, problems[0].Field, problems[0].Reason)
		}
		if _, ok := money.CurrencyScale(a.Asset); !ok {
			return Template{}, fmt.Errorf("account %q: asset %q is not a known currency", a.Code, a.Asset)
		}
		if seen[a.Code] {
			return Template{}, fmt.Errorf("account code %q appears twice", a.Code)
		}
		seen[a.Code] = true
		t.Accounts = append(t.Accounts, spec)
	}
	if len(t.Accounts) == 0 {
		return Template{}, fmt.Errorf("no accounts")
	}
	return t, nil
}

// Assets returns the distinct currencies the template's accounts hold, in
// order of first use.
func (t Template) Assets() []money.Asset {
	var out []money.Asset
	seen := map[string]bool{}
	for _, a := range t.Accounts {
		if seen[a.Asset] {
			continue
		}
		seen[a.Asset] = true
		scale, _ := money.CurrencyScale(a.Asset) // parseTemplate checked it exists
		out = append(out, money.Asset{Code: a.Asset, Kind: money.Currency, Scale: scale})
	}
	return out
}
