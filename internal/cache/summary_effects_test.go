package cache

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func TestValidateSummaryEffects(t *testing.T) {
	none := json.RawMessage(`{"intent":"x","side_effects":["none"],"invariants":[]}`)
	warnings, missing := ValidateSummaryEffects(none, []string{index.EffectFSIO})
	if len(warnings) != 1 || !slices.Contains(missing, index.EffectFSIO) {
		t.Fatalf("none warning = %v missing=%v", warnings, missing)
	}

	partial := json.RawMessage(`{"intent":"x","side_effects":["network_io"],"invariants":[]}`)
	warnings, missing = ValidateSummaryEffects(partial, []string{index.EffectFSIO, index.EffectNetworkIO})
	if len(warnings) != 1 || !slices.Equal(missing, []string{index.EffectFSIO}) {
		t.Fatalf("partial warning = %v missing=%v", warnings, missing)
	}

	complete := json.RawMessage(`{"intent":"x","side_effects":["fs_io","custom_effect"],"invariants":[]}`)
	if warnings, missing := ValidateSummaryEffects(complete, []string{index.EffectFSIO}); len(warnings) != 0 || missing != nil {
		t.Fatalf("complete summary warned: %v %v", warnings, missing)
	}

	if warnings, missing := ValidateSummaryEffects(none, []string{index.EffectNone}); len(warnings) != 0 || missing != nil {
		t.Fatalf("pure summary warned: %v %v", warnings, missing)
	}

	if warnings, missing := ValidateSummaryEffects(json.RawMessage(`{`), []string{index.EffectFSIO}); len(warnings) != 0 || missing != nil {
		t.Fatalf("malformed summary warned: %v %v", warnings, missing)
	}
}

func TestSummaryContextIncludesInferredEffects(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"a/a.go": `package a

import "os"

func Write(name string) error {
	return os.WriteFile(name, []byte("x"), 0o644)
}
`}
	c := openTestCache(t)
	idx := buildSync(t, c, dir, files)
	id := "sym:" + testModule + "/a.Write"
	sc, err := c.SummaryContext(context.Background(), id, idx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sc.SuggestedSideEffects, []string{index.EffectFSIO}) {
		t.Fatalf("suggested effects = %v", sc.SuggestedSideEffects)
	}
	if sc.InferredEffects == nil || len(sc.InferredEffects.Paths) != 1 {
		t.Fatalf("inferred effects = %+v", sc.InferredEffects)
	}
}
