package index

import (
	"fmt"
	"go/types"
	"log/slog"
	"strings"
	"testing"
)

func panicTestBuilder(t *testing.T) *builder {
	t.Helper()
	// Injected panics log at warn level through the default handler; keep
	// the expected noise out of test output.
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &builder{idx: &Index{}}
}

func assertSingleRecordedPanic(t *testing.T, b *builder, site, targetPart, panicPart string) {
	t.Helper()
	if got := len(b.idx.RecoveredPanics); got != 1 {
		t.Fatalf("recovered panics = %d, want 1: %+v", got, b.idx.RecoveredPanics)
	}
	record := b.idx.RecoveredPanics[0]
	if record.Site != site {
		t.Fatalf("site = %q, want %q", record.Site, site)
	}
	if targetPart != "" && !strings.Contains(record.Target, targetPart) {
		t.Fatalf("target = %q, want it to contain %q", record.Target, targetPart)
	}
	if !strings.Contains(record.Panic, panicPart) {
		t.Fatalf("panic = %q, want it to contain %q", record.Panic, panicPart)
	}
	if record.Stack == "" {
		t.Fatal("recorded panic has no stack")
	}
}

func TestSafeImplementsRecordsInjectedPanic(t *testing.T) {
	b := panicTestBuilder(t)
	b.implementsFunc = func(types.Type, *types.Interface) bool {
		panic("forced implements failure")
	}
	iface := types.NewInterfaceType(nil, nil).Complete()
	if b.safeImplements(types.Typ[types.Bool], iface) {
		t.Fatal("safeImplements returned true after injected panic")
	}
	assertSingleRecordedPanic(t, b, "safeImplements", "bool", "forced implements failure")
}

func TestTypeMethodSetRecordsInjectedPanic(t *testing.T) {
	b := panicTestBuilder(t)
	b.newMethodSetFunc = func(types.Type) *types.MethodSet {
		panic("forced method set failure")
	}
	got := b.typeMethodSet(types.Typ[types.Int], nil)
	if got.Value == nil || got.Pointer == nil || len(got.Value) != 0 || len(got.Pointer) != 0 {
		t.Fatalf("typeMethodSet = %+v, want empty non-nil sets after panic", got)
	}
	assertSingleRecordedPanic(t, b, "typeMethodSet", "int", "forced method set failure")
}

func TestLookupFieldOrMethodRecordsInjectedPanic(t *testing.T) {
	b := panicTestBuilder(t)
	b.lookupFieldOrMethodFunc = func(types.Type, bool, *types.Package, string) (types.Object, []int, bool) {
		panic("forced lookup failure")
	}
	structType := types.NewStruct([]*types.Var{types.NewVar(0, nil, "Field", types.Typ[types.Int])}, nil)
	obj, index, ok := b.lookupFieldOrMethod(structType, types.NewPackage("example.com/p", "p"), "Field")
	if ok || obj != nil || index != nil {
		t.Fatalf("lookupFieldOrMethod = %v, %v, %v; want not-found after injected panic", obj, index, ok)
	}
	assertSingleRecordedPanic(t, b, "lookupFieldOrMethod", "struct", "forced lookup failure")
}

func TestGuardedHelpersRecordNothingOnSuccess(t *testing.T) {
	b := panicTestBuilder(t)
	iface := types.NewInterfaceType(nil, nil).Complete()
	if !b.safeImplements(types.Typ[types.Bool], iface) {
		t.Fatal("bool does not implement the empty interface")
	}
	if got := b.typeMethodSet(types.Typ[types.Int], nil); len(got.Value) != 0 || len(got.Pointer) != 0 {
		t.Fatalf("typeMethodSet(int) = %+v, want empty sets", got)
	}
	structType := types.NewStruct([]*types.Var{types.NewVar(0, nil, "Field", types.Typ[types.Int])}, nil)
	obj, _, ok := b.lookupFieldOrMethod(structType, types.NewPackage("example.com/p", "p"), "Field")
	if !ok || obj == nil || obj.Name() != "Field" {
		t.Fatalf("lookupFieldOrMethod = %v, ok=%v; want Field", obj, ok)
	}
	if len(b.idx.RecoveredPanics) != 0 {
		t.Fatalf("clean helpers recorded panics: %+v", b.idx.RecoveredPanics)
	}
}

func TestRecordRecoveredPanicBoundedAndDeduplicated(t *testing.T) {
	b := panicTestBuilder(t)
	for i := 0; i < maxRecoveredPanics+5; i++ {
		b.recordRecoveredPanic("site", fmt.Sprintf("target-%d", i), "boom")
	}
	// An exact duplicate of an already-recorded triple is not recorded again.
	b.recordRecoveredPanic("site", "target-0", "boom")
	if got := len(b.idx.RecoveredPanics); got != maxRecoveredPanics {
		t.Fatalf("recovered panics = %d, want bound %d", got, maxRecoveredPanics)
	}
}

func TestStoreStatusReportsRecoveredPanics(t *testing.T) {
	idx := &Index{RecoveredPanics: []RecoveredPanic{{Site: "safeImplements", Target: "bool", Panic: "boom"}}}
	store := &Store{idx: idx}
	status := store.Status()
	if len(status.RecoveredPanics) != 1 || status.RecoveredPanics[0].Site != "safeImplements" {
		t.Fatalf("status recovered panics = %+v", status.RecoveredPanics)
	}
	status.RecoveredPanics[0].Site = "mutated"
	if idx.RecoveredPanics[0].Site != "safeImplements" {
		t.Fatal("Status shares the recovered-panics slice with the snapshot")
	}
}
