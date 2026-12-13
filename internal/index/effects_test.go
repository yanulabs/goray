package index

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func buildEffectsFixture(t *testing.T) *Index {
	t.Helper()
	root := t.TempDir()
	writeTagModule(t, root, "example.com/effects", map[string]string{
		"effects.go": `package effects

import (
	"net/http"
	"os"
	"os/exec"
	"sync"
)

var global int
var globalMap = map[string]int{}

type Store interface {
	Save(name string) error
}

type DiskStore struct{}

func (DiskStore) Save(name string) error {
	return os.WriteFile(name, []byte("x"), 0o644)
}

func Inner(name string) error {
	return os.WriteFile(name, []byte("x"), 0o644)
}

func Middle(name string) error { return Inner(name) }

func Outer(name string) error { return Middle(name) }

func Pure(x int) int { return x + 1 }

func Panics() { panic("boom") }

func Spawn() { go Pure(1) }

type Counter struct{ Value int }

func (c *Counter) Set(v int) { c.Value = v }

func (c Counter) ValueSet(v int) { c.Value = v }

func MutateGlobal() { global = 2 }

func MutateGlobalMap(key string) { globalMap[key] = 1 }

func SaveVia(s Store, name string) error { return s.Save(name) }

func Apply(f func(string) error, name string) error { return f(name) }

func UseApply(name string) error { return Apply(Inner, name) }

func Fetch(url string) (*http.Response, error) { return http.Get(url) }

func Env() string { return os.Getenv("GORAY_TEST_ENV") }

func Exec() error { return exec.Command("true").Run() }

func RecursionA() { RecursionB() }

func RecursionB() { RecursionA() }

func RecursiveWrite(name string) error {
	if name == "" {
		return RecursiveWrite("x")
	}
	return os.WriteFile(name, []byte("x"), 0o644)
}

func Channel(ch chan int) {
	ch <- 1
	<-ch
	select {
	case ch <- 2:
	default:
	}
}

func Guarded(mu *sync.Mutex) {
	mu.Lock()
	defer mu.Unlock()
}
`,
	})
	idx, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func effectReport(t *testing.T, idx *Index, id string, depth int) EffectReport {
	t.Helper()
	report, ok := idx.Effects(id, depth)
	if !ok {
		t.Fatalf("Effects(%s) not found", id)
	}
	return report
}

func effectNodeIDs(path EffectPath) []string {
	out := make([]string, 0, len(path.Nodes))
	for _, node := range path.Nodes {
		out = append(out, node.SymbolID)
	}
	return out
}

func TestEffectsPureAndTransitiveFilesystemWrite(t *testing.T) {
	idx := buildEffectsFixture(t)

	pure := effectReport(t, idx, "example.com/effects.Pure", 0)
	if !slices.Equal(pure.Direct.Effects, []string{EffectNone}) {
		t.Fatalf("pure direct effects = %v", pure.Direct.Effects)
	}
	if !slices.Equal(pure.Transitive.Effects, []string{EffectNone}) {
		t.Fatalf("pure transitive effects = %v", pure.Transitive.Effects)
	}
	if len(pure.Paths) != 0 {
		t.Fatalf("pure paths = %+v", pure.Paths)
	}

	outer := effectReport(t, idx, "example.com/effects.Outer", 0)
	if !slices.Equal(outer.Direct.Effects, []string{EffectNone}) {
		t.Fatalf("Outer direct effects = %v", outer.Direct.Effects)
	}
	if !slices.Equal(outer.Transitive.Effects, []string{EffectFSIO}) {
		t.Fatalf("Outer transitive effects = %v", outer.Transitive.Effects)
	}
	if len(outer.Paths) != 1 {
		t.Fatalf("Outer paths = %+v", outer.Paths)
	}
	path := outer.Paths[0]
	if path.Effect != EffectFSIO {
		t.Fatalf("path effect = %q", path.Effect)
	}
	wantPath := []string{
		"example.com/effects.Outer",
		"example.com/effects.Middle",
		"example.com/effects.Inner",
	}
	if got := effectNodeIDs(path); !slices.Equal(got, wantPath) {
		t.Fatalf("effect path = %v, want %v", got, wantPath)
	}
	if path.Evidence.Detail != "os.WriteFile" || path.Evidence.File != "effects.go" || path.Evidence.Line == 0 {
		t.Fatalf("effect evidence = %+v", path.Evidence)
	}
	if !slices.Equal(outer.SuggestedSideEffects, []string{EffectFSIO}) {
		t.Fatalf("suggested effects = %v", outer.SuggestedSideEffects)
	}

	direct := effectReport(t, idx, "example.com/effects.Inner", 0)
	if direct.Direct.Effects[0] != EffectFSIO || len(direct.Paths) != 1 || len(direct.Paths[0].Nodes) != 1 {
		t.Fatalf("direct report = %+v", direct)
	}
}

func TestEffectsDepthBoundAndDeterminism(t *testing.T) {
	idx := buildEffectsFixture(t)
	shallow := effectReport(t, idx, "example.com/effects.Outer", 1)
	if slices.Contains(shallow.Transitive.Effects, EffectFSIO) {
		t.Fatalf("depth 1 found fs_io: %+v", shallow)
	}
	if !shallow.Truncated {
		t.Fatalf("depth 1 report not truncated: %+v", shallow)
	}

	first := effectReport(t, idx, "example.com/effects.Outer", 8)
	second := effectReport(t, idx, "example.com/effects.Outer", 8)
	firstJSON, _ := json.Marshal(first)
	secondJSON, _ := json.Marshal(second)
	if string(firstJSON) != string(secondJSON) {
		t.Fatalf("effect report is not deterministic:\n%s\n%s", firstJSON, secondJSON)
	}

	tracked := idx.TrackedView().Effects
	got, ok := tracked("example.com/effects.Outer", 8)
	if !ok || string(mustJSON(t, got)) != string(firstJSON) {
		t.Fatalf("TrackedView effects differ:\n%s\n%s", mustJSON(t, got), firstJSON)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestEffectsDirectKinds(t *testing.T) {
	idx := buildEffectsFixture(t)
	cases := []struct {
		id     string
		effect string
		kind   string
	}{
		{"example.com/effects.Panics", EffectPanics, "builtin"},
		{"example.com/effects.Spawn", EffectSpawnsGoroutine, "go_stmt"},
		{"example.com/effects.Counter.Set", EffectMutatesReceiver, "assignment"},
		{"example.com/effects.MutateGlobal", EffectMutatesGlobal, "assignment"},
		{"example.com/effects.MutateGlobalMap", EffectMutatesGlobal, "assignment"},
		{"example.com/effects.Fetch", EffectNetworkIO, "stdlib_call"},
		{"example.com/effects.Env", EffectEnvRead, "stdlib_call"},
		{"example.com/effects.Exec", EffectExec, "stdlib_call"},
	}
	for _, tc := range cases {
		report := effectReport(t, idx, tc.id, 0)
		if !slices.Contains(report.Direct.Effects, tc.effect) {
			t.Errorf("%s direct effects = %v, want %s", tc.id, report.Direct.Effects, tc.effect)
			continue
		}
		found := false
		for _, ev := range report.Direct.Evidence {
			if ev.Effect == tc.effect && ev.Kind == tc.kind && ev.File != "" && ev.Line > 0 {
				found = true
			}
		}
		if !found {
			t.Errorf("%s has no %s/%s evidence: %+v", tc.id, tc.effect, tc.kind, report.Direct.Evidence)
		}
	}
	valueReceiver := effectReport(t, idx, "example.com/effects.Counter.ValueSet", 0)
	if slices.Contains(valueReceiver.Direct.Effects, EffectMutatesReceiver) {
		t.Fatalf("value receiver mutation was reported: %+v", valueReceiver.Direct)
	}
}

func TestEffectsConcurrencySignals(t *testing.T) {
	idx := buildEffectsFixture(t)
	spawn := effectReport(t, idx, "example.com/effects.Spawn", 0)
	if !slices.ContainsFunc(spawn.Signals, func(s EffectSignal) bool { return s.Signal == "goroutine" }) {
		t.Fatalf("goroutine signal missing: %+v", spawn.Signals)
	}
	if !strings.Contains(spawn.ConcurrencyHint, "spawns goroutines") {
		t.Fatalf("concurrency hint = %q", spawn.ConcurrencyHint)
	}

	channel := effectReport(t, idx, "example.com/effects.Channel", 0)
	for _, signal := range []string{"channel_send", "channel_receive", "select"} {
		if !slices.ContainsFunc(channel.Signals, func(s EffectSignal) bool { return s.Signal == signal }) {
			t.Errorf("%s signal missing: %+v", signal, channel.Signals)
		}
	}
	if !slices.Equal(channel.Transitive.Effects, []string{EffectNone}) {
		t.Fatalf("channel effects = %v, want none", channel.Transitive.Effects)
	}

	guarded := effectReport(t, idx, "example.com/effects.Guarded", 0)
	if !slices.ContainsFunc(guarded.Signals, func(s EffectSignal) bool { return s.Signal == "mutex" }) {
		t.Fatalf("mutex signal missing: %+v", guarded.Signals)
	}
}

func TestEffectsInterfaceDispatchAndFuncValue(t *testing.T) {
	idx := buildEffectsFixture(t)

	viaInterface := effectReport(t, idx, "example.com/effects.SaveVia", 0)
	if !slices.Contains(viaInterface.Transitive.Effects, EffectFSIO) {
		t.Fatalf("interface dispatch effects = %+v", viaInterface.Transitive)
	}
	if len(viaInterface.Paths) != 1 {
		t.Fatalf("interface paths = %+v", viaInterface.Paths)
	}
	if got := effectNodeIDs(viaInterface.Paths[0]); !slices.Contains(got, "example.com/effects.DiskStore.Save") {
		t.Fatalf("interface path = %v", got)
	}

	viaFuncValue := effectReport(t, idx, "example.com/effects.UseApply", 0)
	if !slices.Contains(viaFuncValue.Transitive.Effects, EffectFSIO) {
		t.Fatalf("func_value effects = %+v", viaFuncValue.Transitive)
	}
	if got := effectNodeIDs(viaFuncValue.Paths[0]); !slices.Contains(got, "example.com/effects.Inner") {
		t.Fatalf("func_value path = %v", got)
	}
}

func TestEffectsRecursionTerminates(t *testing.T) {
	idx := buildEffectsFixture(t)
	recursive := effectReport(t, idx, "example.com/effects.RecursionA", 8)
	if !slices.Equal(recursive.Transitive.Effects, []string{EffectNone}) {
		t.Fatalf("recursion effects = %v", recursive.Transitive.Effects)
	}

	write := effectReport(t, idx, "example.com/effects.RecursiveWrite", 8)
	if !slices.Equal(write.Transitive.Effects, []string{EffectFSIO}) {
		t.Fatalf("recursive write effects = %v", write.Transitive.Effects)
	}
	if got := effectNodeIDs(write.Paths[0]); !slices.Equal(got, []string{"example.com/effects.RecursiveWrite"}) {
		t.Fatalf("recursive write path = %v", got)
	}
}

func TestEffectsCanonicalIDAndNonFunction(t *testing.T) {
	idx := buildEffectsFixture(t)
	sym := idx.Symbols["example.com/effects.Outer"]
	if sym == nil {
		t.Fatal("missing Outer")
	}
	if _, ok := idx.Effects(sym.CanonicalID(), 0); !ok {
		t.Fatal("canonical ID lookup failed")
	}
	if _, ok := idx.Effects("example.com/effects.Store", 0); ok {
		t.Fatal("interface should not have effects")
	}
	if _, ok := idx.Effects("example.com/effects.DoesNotExist", 0); ok {
		t.Fatal("missing symbol should not have effects")
	}
}
