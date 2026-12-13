package diff

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/layering"
)

func decodeSARIF(t *testing.T, report Report) map[string]any {
	t.Helper()
	data, err := MarshalSARIF(report)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("SARIF is not valid JSON: %v\n%s", err, data)
	}
	return decoded
}

func sarifRunOf(t *testing.T, decoded map[string]any) map[string]any {
	t.Helper()
	if decoded["$schema"] != "https://json.schemastore.org/sarif-2.1.0.json" || decoded["version"] != "2.1.0" {
		t.Fatalf("log header = %v / %v", decoded["$schema"], decoded["version"])
	}
	runs := decoded["runs"].([]any)
	if len(runs) != 1 {
		t.Fatalf("runs = %d, want 1", len(runs))
	}
	return runs[0].(map[string]any)
}

func TestMarshalSARIFEmptyReport(t *testing.T) {
	decoded := decodeSARIF(t, Report{})
	run := sarifRunOf(t, decoded)
	results, ok := run["results"].([]any)
	if !ok || len(results) != 0 {
		t.Fatalf("results = %v, want explicit empty array", run["results"])
	}
	driver := run["tool"].(map[string]any)["driver"].(map[string]any)
	if driver["name"] != "goray" {
		t.Fatalf("driver = %v", driver)
	}
	rules := driver["rules"].([]any)
	if len(rules) != 6 {
		t.Fatalf("rules = %d, want 6 gate rules", len(rules))
	}
}

func TestMarshalSARIFResults(t *testing.T) {
	report := Report{
		Cycles: Cycles{
			New:         []string{"a -> b -> a"},
			NewSCCEdges: []string{"a -> b"},
		},
		API: API{
			Removed:  []APIChange{{ID: "example.com/x.Old", Kind: "func", File: "x.go", Line: 12}},
			Modified: []APIChange{{ID: "example.com/x.API", Kind: "func", File: "api.go", Line: 3, Before: "func API(int)", After: "func API(string)"}},
			Added:    []APIChange{{ID: "example.com/x.New", Kind: "func", File: "new.go", Line: 1}},
		},
		UndocumentedAPI: []APIChange{{ID: "example.com/x.NoDoc", Kind: "func", File: "nodoc.go", Line: 5}},
		Dead: DeadCode{New: []DeadItem{
			{ID: "example.com/x.Dead", Name: "Dead", Kind: "func", File: "dead.go", Line: 9},
		}},
		Hotspots: Hotspots{New: []Hotspot{
			{ID: "example.com/x.Hot", Name: "Hot", File: "hot.go", Line: 21, AfterCC: 14, AfterLOC: 80},
		}},
		Layering: layering.Report{New: []layering.Violation{
			{Rule: "render-no-cache", File: "internal/render/x.go", Line: 4, Message: "render must not import cache"},
		}},
	}
	run := sarifRunOf(t, decodeSARIF(t, report))
	results := run["results"].([]any)
	// 2 cycle findings (new + SCC edge), 2 breaking (added excluded), and
	// one each of undocumented/dead/hotspot/layering.
	if len(results) != 8 {
		t.Fatalf("results = %d, want 8: %v", len(results), results)
	}
	counts := map[string]int{}
	var breakingLoc map[string]any
	for _, raw := range results {
		result := raw.(map[string]any)
		ruleID := result["ruleId"].(string)
		counts[ruleID]++
		if ruleID == "goray/breaking_api" && breakingLoc == nil {
			if locs, ok := result["locations"].([]any); ok && len(locs) > 0 {
				breakingLoc = locs[0].(map[string]any)
			}
		}
		if ruleID == "goray/cycles" {
			if _, present := result["locations"]; present {
				t.Fatalf("cycle result should have no location: %v", result)
			}
		}
	}
	for ruleID, want := range map[string]int{
		"goray/cycles":            2,
		"goray/breaking_api":      2,
		"goray/undocumented_api":  1,
		"goray/dead_code":         1,
		"goray/untested_hotspots": 1,
		"goray/layering":          1,
	} {
		if counts[ruleID] != want {
			t.Fatalf("rule %s results = %d, want %d (all: %v)", ruleID, counts[ruleID], want, counts)
		}
	}
	if breakingLoc == nil {
		t.Fatal("breaking_api result missing location")
	}
	phys := breakingLoc["physicalLocation"].(map[string]any)
	if phys["artifactLocation"].(map[string]any)["uri"] != "x.go" {
		t.Fatalf("breaking location = %v", phys)
	}
	if phys["region"].(map[string]any)["startLine"] != float64(12) {
		t.Fatalf("breaking region = %v, want startLine 12", phys["region"])
	}
}

func TestMarshalSARIFDeterministic(t *testing.T) {
	report := Report{Dead: DeadCode{New: []DeadItem{{ID: "example.com/x.Dead", File: "d.go", Line: 1}}}}
	first, err := MarshalSARIF(report)
	if err != nil {
		t.Fatal(err)
	}
	second, err := MarshalSARIF(report)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) || !strings.HasSuffix(string(first), "\n") {
		t.Fatal("SARIF output not deterministic or missing trailing newline")
	}
}
