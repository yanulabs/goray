package cache

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/yanulabs/goray/internal/index"
)

func decodeDepManifest(raw string) ([]index.SummaryDependency, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, false
	}
	var deps []index.SummaryDependency
	if err := json.Unmarshal([]byte(raw), &deps); err != nil {
		return nil, false
	}
	if deps == nil {
		deps = []index.SummaryDependency{}
	}
	return deps, true
}

func manifestKey(dep index.SummaryDependency) string {
	return dep.ID + "\x00" + dep.EdgeKind + "\x00" + dep.Member
}

// manifestStaleReasons compares the dependency manifest captured when the
// summary was written with the current working-tree manifest. Signature,
// behavior, and content changes are high-severity; implementation-set changes
// are advisory low-severity markers because dispatch edges hash interface
// method signatures rather than implementation lists.
func manifestStaleReasons(oldRaw, currentRaw string) []StaleReason {
	oldDeps, oldOK := decodeDepManifest(oldRaw)
	currentDeps, currentOK := decodeDepManifest(currentRaw)
	if !oldOK || !currentOK {
		return nil
	}
	oldByKey := make(map[string]index.SummaryDependency, len(oldDeps))
	for _, dep := range oldDeps {
		oldByKey[manifestKey(dep)] = dep
	}
	currentByKey := make(map[string]index.SummaryDependency, len(currentDeps))
	for _, dep := range currentDeps {
		currentByKey[manifestKey(dep)] = dep
	}
	reasons := make([]StaleReason, 0)
	for key, cur := range currentByKey {
		base := StaleReason{
			DependencyID: cur.ID, DependencyKind: cur.Kind,
			EdgeKind: cur.EdgeKind, Member: cur.Member,
		}
		old, ok := oldByKey[key]
		if !ok {
			reason := base
			reason.Reason = StaleReasonDepsChanged
			reason.Severity = StaleSeverityHigh
			reason.Detail = "dependency added"
			reasons = append(reasons, reason)
			continue
		}
		if old.SignatureHash != cur.SignatureHash {
			reason := base
			reason.Reason = StaleReasonSignature
			reason.Severity = StaleSeverityHigh
			reason.Detail = "signature changed"
			reasons = append(reasons, reason)
		}
		if old.Behavior != cur.Behavior {
			reason := base
			reason.Reason = StaleReasonBehavior
			reason.Severity = StaleSeverityHigh
			reason.Detail = behaviorTransition(old.Behavior, cur.Behavior)
			reasons = append(reasons, reason)
		}
		if old.ContentHash != cur.ContentHash {
			reason := base
			reason.Reason = StaleReasonContent
			reason.Severity = StaleSeverityHigh
			reason.Detail = "content changed"
			reasons = append(reasons, reason)
		}
		if old.ImplementationSetHash != cur.ImplementationSetHash {
			reason := base
			reason.Reason = StaleReasonImplementationSet
			reason.Severity = StaleSeverityLow
			reason.Detail = "implementation set changed"
			reasons = append(reasons, reason)
		}
	}
	for key, old := range oldByKey {
		if _, ok := currentByKey[key]; ok {
			continue
		}
		reasons = append(reasons, StaleReason{
			Reason: StaleReasonDepsChanged, Severity: StaleSeverityHigh,
			DependencyID: old.ID, DependencyKind: old.Kind,
			EdgeKind: old.EdgeKind, Member: old.Member,
			Detail: "dependency removed",
		})
	}
	sortStaleReasons(reasons)
	return reasons
}

func behaviorTransition(oldBehavior, newBehavior string) string {
	if oldBehavior == "" {
		oldBehavior = index.EffectNone
	}
	if newBehavior == "" {
		newBehavior = index.EffectNone
	}
	return fmt.Sprintf("effects %s -> %s", oldBehavior, newBehavior)
}

func selfStaleReason(sym *WorkingSymbol) StaleReason {
	return StaleReason{
		Reason: StaleReasonSelfChanged, Severity: StaleSeverityHigh,
		DependencyID: sym.ID, DependencyKind: sym.Kind, EdgeKind: "self",
	}
}

func hasHighStaleReason(reasons []StaleReason) bool {
	for _, reason := range reasons {
		if reason.Severity == StaleSeverityHigh {
			return true
		}
	}
	return false
}

func sortStaleReasons(reasons []StaleReason) {
	sort.SliceStable(reasons, func(i, j int) bool {
		a, b := reasons[i], reasons[j]
		if severityRank(a.Severity) != severityRank(b.Severity) {
			return severityRank(a.Severity) < severityRank(b.Severity)
		}
		if a.DependencyID != b.DependencyID {
			return a.DependencyID < b.DependencyID
		}
		if a.EdgeKind != b.EdgeKind {
			return a.EdgeKind < b.EdgeKind
		}
		if a.Member != b.Member {
			return a.Member < b.Member
		}
		return a.Reason < b.Reason
	})
}

func severityRank(severity string) int {
	if severity == StaleSeverityHigh {
		return 0
	}
	return 1
}
