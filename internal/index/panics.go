package index

import (
	"fmt"
	"go/types"
	"log/slog"
	"runtime/debug"
)

// maxRecoveredPanics bounds the recovered-panic records kept on a snapshot.
// Distinct panics beyond the bound are still recovered; they are only omitted
// from the record so a pathological build cannot flood diagnostics output.
const maxRecoveredPanics = 20

// RecoveredPanic records a panic recovered by a guarded go/types helper
// during indexing. The guarded result is unchanged (the safe empty value);
// the record exists so a real go/types edge case is investigable through
// get_diagnostics and project_info instead of surfacing as silently empty
// results.
type RecoveredPanic struct {
	// Site is the guarded helper that recovered, e.g. "safeImplements".
	Site string `json:"site"`
	// Target identifies the type being processed when the panic occurred.
	Target string `json:"target,omitempty"`
	// Panic is the recovered value, formatted with %v.
	Panic string `json:"panic"`
	// Stack is the goroutine stack captured at recovery time.
	Stack string `json:"stack,omitempty"`
}

// The guarded helpers call go/types through builder fields
// (implementsFunc, instantiateFunc, newMethodSetFunc,
// lookupFieldOrMethodFunc) so tests can force a panic via an injected hook
// on a single builder instead of mutating package state. newBuilder wires
// the real go/types functions; a nil field falls back to the real function,
// which keeps zero-value builders usable in tests.

// recordRecoveredPanic stores one recovered panic on the snapshot being
// built. Identical site/target/panic triples are recorded once, and the list
// is capped at maxRecoveredPanics; each newly recorded panic is logged once
// at warn level through the default slog handler.
func (b *builder) recordRecoveredPanic(site, target string, recovered any) {
	if b == nil || b.idx == nil {
		return
	}
	record := RecoveredPanic{
		Site:   site,
		Target: target,
		Panic:  fmt.Sprint(recovered),
	}
	for _, existing := range b.idx.RecoveredPanics {
		if existing.Site == record.Site && existing.Target == record.Target && existing.Panic == record.Panic {
			return
		}
	}
	if len(b.idx.RecoveredPanics) >= maxRecoveredPanics {
		return
	}
	record.Stack = string(debug.Stack())
	b.idx.RecoveredPanics = append(b.idx.RecoveredPanics, record)
	slog.Warn("recovered panic during indexing", "site", site, "target", target, "panic", record.Panic)
}

func panicTarget(t types.Type) string {
	if t == nil {
		return ""
	}
	return types.TypeString(t, nil)
}
