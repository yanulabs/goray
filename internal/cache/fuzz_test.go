package cache

import "testing"

// FuzzValidateSummary drives summary validation and compaction with
// adversarial JSON: both must return errors, never panic.
func FuzzValidateSummary(f *testing.F) {
	kinds := []string{"func", "method", "type", "file", "package", "module", "bogus", ""}
	samples := []string{
		`{"intent":"x","side_effects":["none"],"invariants":[]}`,
		`{}`,
		`[]`,
		`"text"`,
		`null`,
		`{"intent":123}`,
		`{"intent":"x","side_effects":"none"}`,
		`{`,
		``,
	}
	for _, kind := range kinds {
		for _, sample := range samples {
			f.Add(kind, []byte(sample))
		}
	}
	f.Fuzz(func(_ *testing.T, kind string, data []byte) {
		_ = validateSummary(kind, data)
		_, _ = compactJSON(data)
	})
}
