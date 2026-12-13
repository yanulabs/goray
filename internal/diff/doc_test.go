package diff

import (
	"reflect"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func docTestSymbol(id, doc string, generated, test bool) *index.Symbol {
	return &index.Symbol{
		ID: id, Name: id, Kind: "func", PkgPath: "example.com/docdiff",
		Exported: true, Signature: "func " + id + "()", File: "api.go", Line: 1,
		Doc: doc, Generated: generated, IsTest: test,
	}
}

func TestCompareUndocumentedAPIOnlyReportsNewExports(t *testing.T) {
	base := &index.Index{Symbols: map[string]*index.Symbol{
		"example.com/docdiff.ExistingUndocumented": docTestSymbol("ExistingUndocumented", "", false, false),
		"example.com/docdiff.ExistingDocumented":   docTestSymbol("ExistingDocumented", "ExistingDocumented is documented.", false, false),
	}}
	head := &index.Index{Symbols: map[string]*index.Symbol{
		"example.com/docdiff.ExistingUndocumented": docTestSymbol("ExistingUndocumented", "", false, false),
		"example.com/docdiff.ExistingDocumented":   docTestSymbol("ExistingDocumented", "ExistingDocumented is documented.", false, false),
		"example.com/docdiff.NewUndocumented":      docTestSymbol("NewUndocumented", "", false, false),
		"example.com/docdiff.NewDocumented":        docTestSymbol("NewDocumented", "NewDocumented is documented.", false, false),
		"example.com/docdiff.GeneratedNew":         docTestSymbol("GeneratedNew", "", true, false),
		"example.com/docdiff.TestNew":              docTestSymbol("TestNew", "", false, true),
	}}

	got := compareUndocumentedAPI(base, head)
	want := []APIChange{{
		ID: "sym:example.com/docdiff.NewUndocumented", Name: "NewUndocumented", Kind: "func",
		File: "api.go", Line: 1, Before: "func NewUndocumented()",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("undocumented API = %+v, want %+v", got, want)
	}
	if !GateTriggered(Report{UndocumentedAPI: got}, GateUndocumentedAPI) {
		t.Fatal("new undocumented export did not trigger the gate")
	}
	if GateTriggered(Report{}, GateUndocumentedAPI) {
		t.Fatal("empty report triggered the undocumented_api gate")
	}
	if got := compareUndocumentedAPI(head, head); len(got) != 0 {
		t.Fatalf("identical indexes reported documentation debt: %+v", got)
	}
}

func TestNormalizeGatesAcceptsUndocumentedAPI(t *testing.T) {
	got, err := NormalizeGates([]string{"cycles,undocumented_api"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{GateCycles, GateUndocumentedAPI}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("gates = %v, want %v", got, want)
	}
}
