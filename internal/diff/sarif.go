package diff

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// MarshalSARIF renders a diff report as a SARIF 2.1.0 log for GitHub code
// scanning. Every finding category is emitted as results against stable
// rule IDs (one per gate name); gating itself remains controlled by the
// caller's --fail-on selection and the CLI exit code. Locations are
// included only when the finding carries a file (and line >= 1).
func MarshalSARIF(report Report) ([]byte, error) {
	log := sarifLog{
		Schema:  "https://json.schemastore.org/sarif-2.1.0.json",
		Version: "2.1.0",
		Runs: []sarifRun{{
			Tool: sarifTool{Driver: sarifDriver{
				Name:           "goray",
				InformationURI: "https://github.com/yanulabs/goray",
				Rules:          sarifRules(),
			}},
			Results: reportSARIFResults(report),
		}},
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(log); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool    sarifTool     `json:"tool"`
	Results []sarifResult `json:"results"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name           string      `json:"name"`
	InformationURI string      `json:"informationUri,omitempty"`
	Rules          []sarifRule `json:"rules,omitempty"`
}

type sarifRule struct {
	ID                   string                 `json:"id"`
	Name                 string                 `json:"name"`
	ShortDescription     sarifMessage           `json:"shortDescription"`
	FullDescription      sarifMessage           `json:"fullDescription,omitempty"`
	DefaultConfiguration sarifRuleConfiguration `json:"defaultConfiguration"`
}

type sarifRuleConfiguration struct {
	Level string `json:"level"`
}

type sarifMessage struct {
	Text string `json:"text"`
}

type sarifResult struct {
	RuleID    string          `json:"ruleId"`
	Level     string          `json:"level,omitempty"`
	Message   sarifMessage    `json:"message"`
	Locations []sarifLocation `json:"locations,omitempty"`
}

type sarifLocation struct {
	PhysicalLocation sarifPhysicalLocation `json:"physicalLocation"`
}

type sarifPhysicalLocation struct {
	ArtifactLocation sarifArtifactLocation `json:"artifactLocation"`
	Region           *sarifRegion          `json:"region,omitempty"`
}

type sarifArtifactLocation struct {
	URI string `json:"uri"`
}

type sarifRegion struct {
	StartLine int `json:"startLine"`
}

// sarifRuleIDs maps diff findings to stable SARIF rule IDs, one per gate.
var sarifRuleIDs = []struct {
	id, name, short, full, level string
}{
	{"goray/cycles", "Cycles", "New module dependency cycle", "A new cross-module dependency cycle or SCC edge appeared relative to the base ref.", "error"},
	{"goray/breaking_api", "BreakingAPI", "Breaking exported API change", "An exported symbol was removed or its signature changed relative to the base ref.", "error"},
	{"goray/undocumented_api", "UndocumentedAPI", "New exported symbol without a doc comment", "An exported symbol was added without a leading doc comment.", "warning"},
	{"goray/dead_code", "DeadCode", "Newly dead code", "A production symbol became unreferenced relative to the base ref.", "warning"},
	{"goray/untested_hotspots", "UntestedHotspots", "New untested complexity hotspot", "A complex function became newly unreachable from tests relative to the base ref.", "warning"},
	{"goray/layering", "Layering", "Architecture layering violation", "A dependency violates the .goray.yml layering rules and is new relative to the base ref.", "error"},
}

func sarifRules() []sarifRule {
	rules := make([]sarifRule, 0, len(sarifRuleIDs))
	for _, def := range sarifRuleIDs {
		rules = append(rules, sarifRule{
			ID: def.id, Name: def.name,
			ShortDescription:     sarifMessage{Text: def.short},
			FullDescription:      sarifMessage{Text: def.full},
			DefaultConfiguration: sarifRuleConfiguration{Level: def.level},
		})
	}
	return rules
}

func reportSARIFResults(report Report) []sarifResult {
	results := []sarifResult{}
	add := func(ruleID, message, file string, line int) {
		result := sarifResult{RuleID: ruleID, Message: sarifMessage{Text: message}}
		if file != "" {
			loc := sarifLocation{PhysicalLocation: sarifPhysicalLocation{
				ArtifactLocation: sarifArtifactLocation{URI: file},
			}}
			if line >= 1 {
				loc.PhysicalLocation.Region = &sarifRegion{StartLine: line}
			}
			result.Locations = []sarifLocation{loc}
		}
		results = append(results, result)
	}
	for _, cycle := range report.Cycles.New {
		add("goray/cycles", "new module cycle: "+cycle, "", 0)
	}
	for _, edge := range report.Cycles.NewSCCEdges {
		add("goray/cycles", "new module cycle edge: "+edge, "", 0)
	}
	for _, change := range report.API.Removed {
		add("goray/breaking_api", fmt.Sprintf("removed exported API %s (%s)", change.ID, change.Kind), change.File, change.Line)
	}
	for _, change := range report.API.Modified {
		message := fmt.Sprintf("modified exported API %s (%s)", change.ID, change.Kind)
		if change.Before != "" || change.After != "" {
			message += fmt.Sprintf(": %s -> %s", change.Before, change.After)
		}
		add("goray/breaking_api", message, change.File, change.Line)
	}
	for _, change := range report.UndocumentedAPI {
		add("goray/undocumented_api", fmt.Sprintf("exported symbol %s (%s) added without a doc comment", change.ID, change.Kind), change.File, change.Line)
	}
	for _, item := range report.Dead.New {
		add("goray/dead_code", fmt.Sprintf("newly dead code: %s (%s)", item.ID, item.Kind), item.File, item.Line)
	}
	for _, item := range report.Hotspots.New {
		message := fmt.Sprintf("new untested hotspot %s (complexity %d, %d LOC, test-covered=%v)", item.ID, item.AfterCC, item.AfterLOC, item.TestCovered)
		if item.Executed != nil {
			message += fmt.Sprintf(" executed=%t", *item.Executed)
		}
		if item.CoveragePct != nil {
			message += fmt.Sprintf(" coverage_pct=%.1f", *item.CoveragePct)
		}
		add("goray/untested_hotspots", message, item.File, item.Line)
	}
	for _, violation := range report.Layering.New {
		message := violation.Message
		if message == "" {
			message = fmt.Sprintf("layering violation %s: %s -> %s", violation.Rule, violation.From, violation.To)
		}
		add("goray/layering", message, violation.File, violation.Line)
	}
	return results
}
