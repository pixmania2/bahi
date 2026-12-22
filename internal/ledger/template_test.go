package ledger

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/pixmania2/bahi/internal/money"
)

// The shipped template is exactly the list in the W2-03 issue, which
// follows docs/reference/from-accounting-product.md §2.
func TestInSMBTradingTemplate(t *testing.T) {
	want := strings.Split(`1000 Cash in hand (asset)
1010 Bank account (asset)
1200 Stock (asset)
1310 Input CGST (asset)
1311 Input SGST (asset)
1312 Input IGST (asset)
1999 Suspense (asset)
2310 Output CGST (liability)
2311 Output SGST (liability)
2312 Output IGST (liability)
3000 Capital and opening balances (equity)
4000 Sales (income)
4010 Sales returns (income)
4100 Charges recovered from parties (income)
4200 Discount received (income)
5000 Cost of goods sold (expense)
5100 Stock written off (expense)
5200 Discount allowed (expense)
5900 Round off (expense)`, "\n")

	tmpl, ok := TemplateByName("in-smb-trading")
	if !ok {
		t.Fatal("template not found")
	}
	var got []string
	for _, a := range tmpl.Accounts {
		got = append(got, fmt.Sprintf("%s %s (%s)", a.Code, a.Name, a.Type))
		if a.Asset != "INR" || a.Flags != 0 {
			t.Errorf("%s: asset %q, flags %d; want INR and no flags", a.Code, a.Asset, a.Flags)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("accounts:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if a := tmpl.Assets(); !slices.Equal(a, []money.Asset{{Code: "INR", Kind: money.Currency, Scale: 2}}) {
		t.Errorf("Assets() = %v", a)
	}
	if _, ok := TemplateByName("nope"); ok {
		t.Error("unknown template found")
	}
}

func TestParseTemplateRejects(t *testing.T) {
	const good = `{"code":"1","name":"A","type":"asset","asset":"INR","flags":["SYSTEM_ONLY"]}`
	if tmpl, err := parseTemplate("t", []byte(`{"accounts":[`+good+`]}`)); err != nil || tmpl.Accounts[0].Flags != SystemOnly {
		t.Fatalf("good template: %+v, %v", tmpl, err)
	}
	for name, accounts := range map[string]string{
		"no accounts":     ``,
		"duplicate code":  good + `,` + good,
		"bad type":        strings.Replace(good, `"type":"asset"`, `"type":"x"`, 1),
		"unknown flag":    strings.Replace(good, "SYSTEM_ONLY", "X", 1),
		"not a currency":  strings.Replace(good, "INR", "ACME", 1),
		"unknown member":  strings.Replace(good, `"name"`, `"title"`, 1),
		"not an array el": `1`,
	} {
		if _, err := parseTemplate("t", []byte(`{"accounts":[`+accounts+`]}`)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
