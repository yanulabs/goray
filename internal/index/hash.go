package index

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/printer"
	"go/token"
	"go/types"
	"hash"
	"io"
	"sort"
	"strings"
)

// typeCanonicalizer owns canonical type-form computation: memoized named
// type digests, the active computation stack, and cycle accounting. It was
// extracted from builder (#108) so the canonicalization phase carries its
// own cohesive state instead of widening the builder.
type typeCanonicalizer struct {
	canonicalTypes  map[types.Type]*canonicalTypeState
	canonicalStack  []types.Type
	canonicalCycles int
	inModule        func(string) bool
}

func newTypeCanonicalizer(inModule func(string) bool) *typeCanonicalizer {
	return &typeCanonicalizer{inModule: inModule}
}

func hashText(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func hashParts(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		_, _ = h.Write([]byte(part))
		_, _ = h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func contentHash(self, dep string) string {
	return hashText(self + "\n" + dep)
}

func hashSorted(lines []string) string {
	sort.Strings(lines)
	return hashParts(lines...)
}

func printNode(node ast.Node) string {
	if node == nil {
		return ""
	}
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, token.NewFileSet(), node); err != nil {
		return ""
	}
	return buf.String()
}

func normalizeDoc(text string) string {
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func isDirective(line string) bool {
	line = strings.TrimSpace(line)
	return strings.HasPrefix(line, "//go:") ||
		strings.HasPrefix(line, "//nolint") ||
		strings.HasPrefix(line, "// +build")
}

func directiveLines(groups []*ast.CommentGroup) []string {
	seen := map[string]struct{}{}
	for _, group := range groups {
		if group == nil {
			continue
		}
		for _, comment := range group.List {
			line := strings.TrimSpace(comment.Text)
			if isDirective(line) {
				seen[line] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for line := range seen {
		out = append(out, line)
	}
	sort.Strings(out)
	return out
}

func nodeDirectives(file *ast.File, node ast.Node, docs ...*ast.CommentGroup) []string {
	if file == nil || node == nil {
		return nil
	}
	groups := make([]*ast.CommentGroup, 0, len(docs)+2)
	groups = append(groups, docs...)
	for _, group := range file.Comments {
		if group.Pos() >= node.Pos() && group.End() <= node.End() {
			groups = append(groups, group)
		}
	}
	return directiveLines(groups)
}

type canonicalHashWriter struct {
	h hash.Hash
}

func (w canonicalHashWriter) Write(p []byte) (int, error) {
	return w.h.Write(p)
}

// canonicalTypeState is the per-build memo for one in-module named or alias
// type. Acyclic definitions are represented by a digest so shared sub-DAGs are
// expanded exactly once. Cyclic definitions fall back to structural expansion
// with cycle markers, which keeps recursive types finite and deterministic.
type canonicalTypeState struct {
	digest    string
	computing bool
	cyclic    bool
}

func writeCanonicalString(w io.Writer, text string) {
	_, _ = io.WriteString(w, text)
}

// canonicalSignatureHash hashes the exact historical signature input
// (printed syntax, newline, canonical type) without materializing the canonical
// type as a potentially large temporary string.
func (c *typeCanonicalizer) canonicalSignatureHash(printed string, t types.Type) string {
	h := sha256.New()
	_, _ = h.Write([]byte(printed))
	_, _ = h.Write([]byte{'\n'})
	c.writeCanonicalType(canonicalHashWriter{h: h}, t, map[types.Type]int{})
	return hex.EncodeToString(h.Sum(nil))
}

func (c *typeCanonicalizer) writeCanonicalType(sb io.Writer, t types.Type, active map[types.Type]int) {
	if t == nil {
		writeCanonicalString(sb, "<nil>")
		return
	}
	switch typ := t.(type) {
	case *types.Named:
		c.writeNamedTypeRef(sb, typ, typ.Obj(), typ.TypeArgs(), typ.Underlying(), active)
		return
	case *types.Alias:
		c.writeNamedTypeRef(sb, typ, typ.Obj(), typ.TypeArgs(), typ.Underlying(), active)
		return
	}
	if depth, ok := active[t]; ok {
		c.canonicalCycles++
		_, _ = fmt.Fprintf(sb, "cycle(%d)", depth)
		return
	}
	depth := len(active)
	active[t] = depth
	defer delete(active, t)

	switch typ := t.(type) {
	case *types.Basic:
		writeCanonicalString(sb, typ.Name())
	case *types.Pointer:
		writeCanonicalString(sb, "*")
		c.writeCanonicalType(sb, typ.Elem(), active)
	case *types.Slice:
		writeCanonicalString(sb, "[]")
		c.writeCanonicalType(sb, typ.Elem(), active)
	case *types.Array:
		_, _ = fmt.Fprintf(sb, "[%d]", typ.Len())
		c.writeCanonicalType(sb, typ.Elem(), active)
	case *types.Map:
		writeCanonicalString(sb, "map[")
		c.writeCanonicalType(sb, typ.Key(), active)
		writeCanonicalString(sb, "]")
		c.writeCanonicalType(sb, typ.Elem(), active)
	case *types.Chan:
		c.writeChanType(sb, typ, active)
	default:
		c.writeCanonicalComposite(sb, t, active)
	}
}

func (c *typeCanonicalizer) writeCanonicalComposite(sb io.Writer, t types.Type, active map[types.Type]int) {
	switch typ := t.(type) {
	case *types.Signature:
		c.writeSignatureType(sb, typ, active, true)
	case *types.Struct:
		c.writeStructType(sb, typ, active)
	case *types.Interface:
		c.writeInterfaceType(sb, typ, active)
	case *types.Tuple:
		c.writeTuple(sb, typ, active)
	case *types.TypeParam:
		c.writeTypeParamType(sb, typ, active)
	case *types.Union:
		c.writeUnionType(sb, typ, active)
	default:
		c.writeFallbackType(sb, t)
	}
}

func (c *typeCanonicalizer) writeNamedTypeRef(sb io.Writer, t types.Type, obj *types.TypeName, args *types.TypeList, underlying types.Type, active map[types.Type]int) {
	if obj == nil || obj.Pkg() == nil || !c.inModule(obj.Pkg().Path()) {
		writeCanonicalString(sb, typeObjectName(obj))
		c.writeTypeArgs(sb, args, active)
		return
	}
	state := c.canonicalTypeState(t)
	if state.computing {
		c.markCanonicalCycle(t)
		// Only digest renderings can observe a computing type; the caller
		// discards this buffer once the cycle is marked.
		c.canonicalCycles++
		writeCanonicalString(sb, "<cycle>")
		return
	}
	if depth, ok := active[t]; ok {
		c.canonicalCycles++
		_, _ = fmt.Fprintf(sb, "cycle(%d)", depth)
		return
	}
	if state.digest != "" {
		c.writeNamedTypeDigest(sb, obj, args, state.digest, active)
		return
	}
	if state.cyclic {
		c.writeNamedTypeStructural(sb, t, obj, args, underlying, active)
		return
	}
	digest, cyclic := c.computeCanonicalNamedType(t, obj, args, underlying)
	if cyclic {
		c.writeNamedTypeStructural(sb, t, obj, args, underlying, active)
		return
	}
	c.writeNamedTypeDigest(sb, obj, args, digest, active)
}

func (c *typeCanonicalizer) writeNamedTypeDigest(sb io.Writer, obj *types.TypeName, args *types.TypeList, digest string, active map[types.Type]int) {
	writeCanonicalString(sb, typeObjectName(obj))
	c.writeTypeArgs(sb, args, active)
	writeCanonicalString(sb, "{")
	writeCanonicalString(sb, digest)
	writeCanonicalString(sb, "}")
}

func (c *typeCanonicalizer) writeNamedTypeStructural(sb io.Writer, t types.Type, obj *types.TypeName, args *types.TypeList, underlying types.Type, active map[types.Type]int) {
	depth := len(active)
	active[t] = depth
	defer delete(active, t)
	writeCanonicalString(sb, typeObjectName(obj))
	c.writeTypeArgs(sb, args, active)
	writeCanonicalString(sb, "{")
	c.writeCanonicalType(sb, underlying, active)
	writeCanonicalString(sb, "}")
}

func (c *typeCanonicalizer) computeCanonicalNamedType(t types.Type, obj *types.TypeName, args *types.TypeList, underlying types.Type) (string, bool) {
	state := c.canonicalTypeState(t)
	state.computing = true
	c.canonicalStack = append(c.canonicalStack, t)
	defer func() {
		c.canonicalStack = c.canonicalStack[:len(c.canonicalStack)-1]
		state.computing = false
	}()

	var buf strings.Builder
	writeCanonicalString(&buf, typeObjectName(obj))
	c.writeTypeArgs(&buf, args, map[types.Type]int{})
	writeCanonicalString(&buf, "{")
	cycles := c.canonicalCycles
	c.writeCanonicalType(&buf, underlying, map[types.Type]int{})
	writeCanonicalString(&buf, "}")
	if state.cyclic || c.canonicalCycles != cycles {
		state.cyclic = true
		return "", true
	}
	state.digest = hashText(buf.String())
	return state.digest, false
}

func (c *typeCanonicalizer) canonicalTypeState(t types.Type) *canonicalTypeState {
	if c.canonicalTypes == nil {
		c.canonicalTypes = map[types.Type]*canonicalTypeState{}
	}
	state := c.canonicalTypes[t]
	if state == nil {
		state = &canonicalTypeState{}
		c.canonicalTypes[t] = state
	}
	return state
}

func (c *typeCanonicalizer) markCanonicalCycle(t types.Type) {
	start := -1
	for i, item := range c.canonicalStack {
		if item == t {
			start = i
			break
		}
	}
	if start < 0 {
		return
	}
	for _, item := range c.canonicalStack[start:] {
		c.canonicalTypeState(item).cyclic = true
	}
}

func (c *typeCanonicalizer) writeChanType(sb io.Writer, typ *types.Chan, active map[types.Type]int) {
	switch typ.Dir() {
	case types.SendOnly:
		writeCanonicalString(sb, "chan<- ")
	case types.RecvOnly:
		writeCanonicalString(sb, "<-chan ")
	case types.SendRecv:
		writeCanonicalString(sb, "chan ")
	default:
		writeCanonicalString(sb, "chan ")
	}
	c.writeCanonicalType(sb, typ.Elem(), active)
}

func (c *typeCanonicalizer) writeSignatureType(sb io.Writer, typ *types.Signature, active map[types.Type]int, includeRecv bool) {
	if includeRecv && typ.Recv() != nil {
		writeCanonicalString(sb, "recv(")
		c.writeCanonicalType(sb, typ.Recv().Type(), active)
		writeCanonicalString(sb, ") ")
	}
	c.writeSignatureTypeParams(sb, typ.TypeParams(), active)
	writeCanonicalString(sb, "func(")
	c.writeParams(sb, typ.Params(), typ.Variadic(), active)
	writeCanonicalString(sb, ") (")
	c.writeTuple(sb, typ.Results(), active)
	writeCanonicalString(sb, ")")
}

func (c *typeCanonicalizer) writeSignatureTypeParams(sb io.Writer, params *types.TypeParamList, active map[types.Type]int) {
	if params == nil || params.Len() == 0 {
		return
	}
	writeCanonicalString(sb, "[")
	for i := 0; i < params.Len(); i++ {
		if i > 0 {
			writeCanonicalString(sb, ", ")
		}
		c.writeCanonicalType(sb, params.At(i), active)
	}
	writeCanonicalString(sb, "]")
}

func (c *typeCanonicalizer) writeStructType(sb io.Writer, typ *types.Struct, active map[types.Type]int) {
	writeCanonicalString(sb, "struct{")
	for i := 0; i < typ.NumFields(); i++ {
		if i > 0 {
			writeCanonicalString(sb, "; ")
		}
		c.writeStructField(sb, typ, i, active)
	}
	writeCanonicalString(sb, "}")
}

func (c *typeCanonicalizer) writeStructField(sb io.Writer, typ *types.Struct, i int, active map[types.Type]int) {
	field := typ.Field(i)
	if field.Embedded() {
		writeCanonicalString(sb, "embedded ")
	} else {
		writeCanonicalString(sb, field.Name())
		writeCanonicalString(sb, " ")
	}
	c.writeCanonicalType(sb, field.Type(), active)
	if tag := typ.Tag(i); tag != "" {
		_, _ = fmt.Fprintf(sb, " %q", tag)
	}
}

func (c *typeCanonicalizer) writeInterfaceType(sb io.Writer, typ *types.Interface, active map[types.Type]int) {
	writeCanonicalString(sb, "interface{")
	for i := 0; i < typ.NumMethods(); i++ {
		if i > 0 {
			writeCanonicalString(sb, "; ")
		}
		method := typ.Method(i)
		writeCanonicalString(sb, method.Name())
		if sig, ok := method.Type().(*types.Signature); ok {
			c.writeInterfaceMethod(sb, sig, active)
		} else {
			c.writeCanonicalType(sb, method.Type(), active)
		}
	}
	for i := 0; i < typ.NumEmbeddeds(); i++ {
		if typ.NumMethods() > 0 || i > 0 {
			writeCanonicalString(sb, "; ")
		}
		c.writeCanonicalType(sb, typ.EmbeddedType(i), active)
	}
	writeCanonicalString(sb, "}")
}

func (c *typeCanonicalizer) writeInterfaceMethod(sb io.Writer, sig *types.Signature, active map[types.Type]int) {
	if depth, ok := active[sig]; ok {
		_, _ = fmt.Fprintf(sb, "cycle(%d)", depth)
		return
	}
	depth := len(active)
	active[sig] = depth
	defer delete(active, sig)
	c.writeSignatureType(sb, sig, active, false)
}

func (c *typeCanonicalizer) writeTypeParamType(sb io.Writer, typ *types.TypeParam, active map[types.Type]int) {
	writeCanonicalString(sb, typ.Obj().Name())
	if typ.Constraint() != nil {
		writeCanonicalString(sb, " ")
		c.writeCanonicalType(sb, typ.Constraint(), active)
	}
}

func (c *typeCanonicalizer) writeUnionType(sb io.Writer, typ *types.Union, active map[types.Type]int) {
	for i := 0; i < typ.Len(); i++ {
		if i > 0 {
			writeCanonicalString(sb, "|")
		}
		term := typ.Term(i)
		if term.Tilde() {
			writeCanonicalString(sb, "~")
		}
		c.writeCanonicalType(sb, term.Type(), active)
	}
}

func (c *typeCanonicalizer) writeFallbackType(sb io.Writer, t types.Type) {
	writeCanonicalString(sb, types.TypeString(t, func(pkg *types.Package) string {
		if pkg == nil {
			return ""
		}
		return pkg.Path()
	}))
}

func (c *typeCanonicalizer) writeTypeArgs(sb io.Writer, args *types.TypeList, active map[types.Type]int) {
	if args == nil || args.Len() == 0 {
		return
	}
	writeCanonicalString(sb, "[")
	for i := 0; i < args.Len(); i++ {
		if i > 0 {
			writeCanonicalString(sb, ", ")
		}
		c.writeCanonicalType(sb, args.At(i), active)
	}
	writeCanonicalString(sb, "]")
}

func (c *typeCanonicalizer) writeTuple(sb io.Writer, tuple *types.Tuple, active map[types.Type]int) {
	if tuple == nil {
		return
	}
	for i := 0; i < tuple.Len(); i++ {
		if i > 0 {
			writeCanonicalString(sb, ", ")
		}
		c.writeCanonicalType(sb, tuple.At(i).Type(), active)
	}
}

func (c *typeCanonicalizer) writeParams(sb io.Writer, tuple *types.Tuple, variadic bool, active map[types.Type]int) {
	if tuple == nil {
		return
	}
	for i := 0; i < tuple.Len(); i++ {
		if i > 0 {
			writeCanonicalString(sb, ", ")
		}
		typ := tuple.At(i).Type()
		if variadic && i == tuple.Len()-1 {
			if slice, ok := typ.(*types.Slice); ok {
				writeCanonicalString(sb, "...")
				c.writeCanonicalType(sb, slice.Elem(), active)
				continue
			}
		}
		c.writeCanonicalType(sb, typ, active)
	}
}

func typeObjectName(obj *types.TypeName) string {
	if obj == nil {
		return "<nil>"
	}
	if obj.Pkg() == nil {
		return obj.Name()
	}
	return obj.Pkg().Path() + "." + obj.Name()
}
