package render

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHTMLSymbolChurnFields(t *testing.T) {
	plain, err := json.Marshal(HTMLSymbol{ID: "sym:example.com/app.Plain", Name: "Plain", Kind: "func"})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"churn", "commits", "authors", "churn_risk"} {
		if strings.Contains(string(plain), `"`+key+`"`) {
			t.Fatalf("plain symbol should omit %s: %s", key, plain)
		}
	}

	report := emptyReport()
	report.Symbols[0].Churn = 5
	report.Symbols[0].Commits = 3
	report.Symbols[0].Authors = 2
	report.Symbols[0].ChurnRisk = 20
	html, err := RenderHTML(report)
	if err != nil {
		t.Fatal(err)
	}
	var decoded HTMLReport
	if err := json.Unmarshal([]byte(htmlPayload(t, html)), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Symbols[0].Churn != 5 || decoded.Symbols[0].Commits != 3 ||
		decoded.Symbols[0].Authors != 2 || decoded.Symbols[0].ChurnRisk != 20 {
		t.Fatalf("churn fields not serialized: %+v", decoded.Symbols[0])
	}
	if len(decoded.Hotspots) != 1 || decoded.Hotspots[0].ChurnRisk != 20 {
		t.Fatalf("hotspot churn not serialized: %+v", decoded.Hotspots)
	}
}
