package index

import (
	"context"
	"slices"
	"testing"
)

func buildGenericsFixture(t *testing.T) *Index {
	t.Helper()
	root := t.TempDir()
	writeTagModule(t, root, "example.com/generics", map[string]string{
		"ports/ports.go": `package ports

type Charger interface{ Charge(int) error }

type Reader[T any] interface{ Read() T }

type Sink[T any] interface{ Write(T) error }

type NamedReader[T any] interface {
	Reader[T]
	Name() string
}

type Getter[T comparable] interface{ Get() T }

type Pair[A, B any] interface {
	First() B
	Second() A
}

type Marker[T any, A any] interface{ Mark() }

type IntValue interface{ Value() int }

type StringReader interface{ Read() string }
`,
		"impls/impls.go": `package impls

import (
	"fmt"

	"example.com/generics/ports"
)

type Box[T any] struct{ Value T }

func (b Box[T]) Charge(int) error { return nil }
func (b Box[T]) Read() T          { return b.Value }

type PointerBox[T any] struct{ Value T }

func (b *PointerBox[T]) Charge(int) error { return nil }

type File struct{}

func (File) Read() []byte { return nil }

type ByteSink struct{}

func (ByteSink) Write([]byte) error { return nil }

type GenericSink[T any] struct{}

func (GenericSink[T]) Write(T) error { return nil }

type PairBox[T comparable] struct{ Value T }

func (b PairBox[T]) Get() T { return b.Value }

type AnyGetter[T any] struct{ Value T }

func (g AnyGetter[T]) Get() T { return g.Value }

type PairImpl[X, Y any] struct{}

func (PairImpl[X, Y]) First() X  { return *new(X) }
func (PairImpl[X, Y]) Second() Y { return *new(Y) }

type Source struct{}

func (Source) Read() string { return "" }

type NamedSource struct{}

func (NamedSource) Read() string { return "" }
func (NamedSource) Name() string { return "named" }

type Dynamic[T any] struct{}

func (Dynamic[T]) Value() T { return *new(T) }

type IntValue struct{}

func (IntValue) Value() int { return 0 }

type StringValue struct{}

func (StringValue) Value() string { return "" }

type Marked struct{}

func (Marked) Mark() {}

type Named[T any] struct{ Name string }

func (n Named[T]) String() string { return n.Name }

func Format(n Named[int]) string { return fmt.Sprint(n) }

func UseReader[T any](r ports.Reader[T]) T { return r.Read() }

func UseConstraint[T ports.Reader[int]](r T) int { return r.Read() }
`,
	})
	idx, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func implMatch(t *testing.T, matches []ImplMatch, typeID string) ImplMatch {
	t.Helper()
	for _, match := range matches {
		if match.TypeID == typeID {
			return match
		}
	}
	t.Fatalf("%s missing from %+v", typeID, matches)
	return ImplMatch{}
}

func TestGenericTypeImplementsNonGenericInterface(t *testing.T) {
	idx := buildGenericsFixture(t)
	const (
		pkg       = "example.com/generics/impls"
		chargerID = "example.com/generics/ports.Charger"
	)
	impls := idx.IfaceImpls[chargerID]
	box := implMatch(t, impls, pkg+".Box")
	if box.ViaPtr {
		t.Fatalf("Box should implement Charger via its value method set: %+v", box)
	}
	if got := box.MethodIDs["Charge"]; got != pkg+".Box.Charge" {
		t.Fatalf("Box.Charge mapping = %q", got)
	}
	ptrBox := implMatch(t, impls, pkg+".PointerBox")
	if !ptrBox.ViaPtr {
		t.Fatalf("PointerBox should implement Charger via its pointer method set: %+v", ptrBox)
	}
	if !slices.ContainsFunc(idx.TypeImpls[pkg+".Box"], func(m ImplMatch) bool {
		return m.IfaceID == chargerID
	}) {
		t.Fatalf("TypeImpls missing Charger for Box: %+v", idx.TypeImpls[pkg+".Box"])
	}
	if !idx.IfaceMethods[pkg+".Box.Charge"] || !idx.IfaceMethods[pkg+".PointerBox.Charge"] {
		t.Fatal("generic methods were not recorded as interface satisfiers")
	}
}

func TestGenericTypeImplementsGenericInterface(t *testing.T) {
	idx := buildGenericsFixture(t)
	const (
		pkg      = "example.com/generics/impls"
		readerID = "example.com/generics/ports.Reader"
	)
	impls := idx.IfaceImpls[readerID]
	box := implMatch(t, impls, pkg+".Box")
	if box.ViaPtr {
		t.Fatalf("Box should implement Reader via its value method set: %+v", box)
	}
	if got := box.MethodIDs["Read"]; got != pkg+".Box.Read" {
		t.Fatalf("Box.Read mapping = %q", got)
	}
	file := implMatch(t, impls, pkg+".File")
	if got := file.MethodIDs["Read"]; got != pkg+".File.Read" {
		t.Fatalf("File.Read mapping = %q", got)
	}
	source := implMatch(t, impls, pkg+".Source")
	if got := source.MethodIDs["Read"]; got != pkg+".Source.Read" {
		t.Fatalf("Source.Read mapping = %q", got)
	}
	if !slices.ContainsFunc(idx.TypeImpls[pkg+".Box"], func(m ImplMatch) bool {
		return m.IfaceID == readerID
	}) {
		t.Fatalf("TypeImpls missing Reader for Box: %+v", idx.TypeImpls[pkg+".Box"])
	}

	namedID := "example.com/generics/ports.NamedReader"
	namedSource := implMatch(t, idx.IfaceImpls[namedID], pkg+".NamedSource")
	if got := namedSource.MethodIDs["Read"]; got != pkg+".NamedSource.Read" {
		t.Fatalf("NamedSource.Read mapping = %q", got)
	}
	if got := namedSource.MethodIDs["Name"]; got != pkg+".NamedSource.Name" {
		t.Fatalf("NamedSource.Name mapping = %q", got)
	}
}

func TestGenericInterfaceInferenceUsesParametersAndPermutation(t *testing.T) {
	idx := buildGenericsFixture(t)
	const pkg = "example.com/generics/impls"

	sinkID := "example.com/generics/ports.Sink"
	byteSink := implMatch(t, idx.IfaceImpls[sinkID], pkg+".ByteSink")
	if got := byteSink.MethodIDs["Write"]; got != pkg+".ByteSink.Write" {
		t.Fatalf("ByteSink.Write mapping = %q", got)
	}
	genericSink := implMatch(t, idx.IfaceImpls[sinkID], pkg+".GenericSink")
	if got := genericSink.MethodIDs["Write"]; got != pkg+".GenericSink.Write" {
		t.Fatalf("GenericSink.Write mapping = %q", got)
	}

	pairID := "example.com/generics/ports.Pair"
	pairImpl := implMatch(t, idx.IfaceImpls[pairID], pkg+".PairImpl")
	if got := pairImpl.MethodIDs["First"]; got != pkg+".PairImpl.First" {
		t.Fatalf("PairImpl.First mapping = %q", got)
	}
	if got := pairImpl.MethodIDs["Second"]; got != pkg+".PairImpl.Second" {
		t.Fatalf("PairImpl.Second mapping = %q", got)
	}

	// Marker's second type parameter never appears in a method signature. The
	// solver must still find a valid witness for it.
	markerID := "example.com/generics/ports.Marker"
	marked := implMatch(t, idx.IfaceImpls[markerID], pkg+".Marked")
	if got := marked.MethodIDs["Mark"]; got != pkg+".Marked.Mark" {
		t.Fatalf("Marked.Mark mapping = %q", got)
	}
}

func TestConstrainedGenericInterface(t *testing.T) {
	idx := buildGenericsFixture(t)
	const (
		pkg      = "example.com/generics/impls"
		getterID = "example.com/generics/ports.Getter"
	)
	impls := idx.IfaceImpls[getterID]
	if !slices.ContainsFunc(impls, func(m ImplMatch) bool { return m.TypeID == pkg+".PairBox" }) {
		t.Fatalf("PairBox missing from Getter implementations: %+v", impls)
	}
	if slices.ContainsFunc(impls, func(m ImplMatch) bool { return m.TypeID == pkg+".AnyGetter" }) {
		t.Fatalf("AnyGetter's unconstrained type parameter cannot satisfy comparable: %+v", impls)
	}
}

func TestGenericMatchingNegativeCases(t *testing.T) {
	idx := buildGenericsFixture(t)
	const pkg = "example.com/generics/impls"

	for _, test := range []struct {
		ifaceID string
		typeID  string
	}{
		{"example.com/generics/ports.StringReader", pkg + ".File"},
		{"example.com/generics/ports.IntValue", pkg + ".StringValue"},
		// Dynamic's Value() T is only compatible with IntValue when T is
		// instantiated to int. Generic types are reported only when their
		// generic method set satisfies the interface for every valid
		// instantiation, so this stays out.
		{"example.com/generics/ports.IntValue", pkg + ".Dynamic"},
	} {
		if slices.ContainsFunc(idx.IfaceImpls[test.ifaceID], func(m ImplMatch) bool {
			return m.TypeID == test.typeID
		}) {
			t.Fatalf("%s incorrectly reported as implementing %s: %+v", test.typeID, test.ifaceID, idx.IfaceImpls[test.ifaceID])
		}
	}
	if slices.ContainsFunc(idx.TypeImpls[pkg+".Dynamic"], func(m ImplMatch) bool {
		return m.IfaceID == "example.com/generics/ports.IntValue"
	}) {
		t.Fatalf("Dynamic incorrectly listed as IntValue: %+v", idx.TypeImpls[pkg+".Dynamic"])
	}
}

func TestGenericTypeSatisfiesImportedInterface(t *testing.T) {
	idx := buildGenericsFixture(t)
	if !idx.IfaceMethods["example.com/generics/impls.Named.String"] {
		t.Fatal("generic type satisfaction of fmt.Stringer not recorded")
	}
}

func TestGenericInterfaceDispatchEdges(t *testing.T) {
	idx := buildGenericsFixture(t)
	const (
		pkg      = "example.com/generics/impls"
		useID    = pkg + ".UseReader"
		useCstr  = pkg + ".UseConstraint"
		readerID = "example.com/generics/ports.Reader"
	)
	for _, methodID := range []string{pkg + ".Box.Read", pkg + ".File.Read"} {
		for _, callerID := range []string{useID, useCstr} {
			if !slices.Contains(idx.Callers[methodID], callerID) {
				t.Fatalf("dispatch caller %s missing for %s: %+v", callerID, methodID, idx.Callers[methodID])
			}
			edge, ok := idx.CallEdgeKinds[callerID+"\x00"+methodID]
			if !ok || edge.Kind != "interface_dispatch" || edge.Via != readerID {
				t.Fatalf("dispatch edge for %s -> %s = %+v, ok=%v", callerID, methodID, edge, ok)
			}
		}
	}
}
