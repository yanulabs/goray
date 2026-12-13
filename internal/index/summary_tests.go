package index

import (
	"go/ast"
	"go/token"
	"strings"

	"golang.org/x/tools/go/packages"
)

// addTestFileSummaries indexes test files from syntax already parsed by the
// package loader. Reading and re-parsing *_test.go from disk duplicated work
// and ignored active build tags.
func (b *builder) addTestFileSummaries(
	p *packages.Package,
	pkgRec *summaryPackage,
	testFiles []testSyntaxFile,
	data *SummaryData,
	files map[string]*summaryFile,
	decls map[string]*summaryDecl,
	forced map[string]bool,
) {
	pkg := b.idx.Packages[p.PkgPath]
	if pkg == nil || len(testFiles) == 0 {
		return
	}
	for _, testFile := range testFiles {
		ctx, ok := b.addTestFileRecord(p, pkgRec, testFile, data, files, decls, forced)
		if !ok {
			continue
		}
		for _, decl := range ctx.file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				addTestFuncDecl(ctx, d)
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok {
						addTestTypeSpec(ctx, d, ts)
					}
				}
			}
		}
	}
}

// testFileSummaryContext carries the per-test-file state shared by the
// declaration recorders below.
type testFileSummaryContext struct {
	pkgPath   string
	module    string
	file      *ast.File
	fset      *token.FileSet
	fileID    string
	filePath  string
	generated bool
	decls     map[string]*summaryDecl
}

// addTestFileRecord registers one test file symbol and returns its recording
// context, or false when the file is unparseable, already recorded, or its
// facts cannot be loaded.
func (b *builder) addTestFileRecord(
	p *packages.Package,
	pkgRec *summaryPackage,
	testFile testSyntaxFile,
	data *SummaryData,
	files map[string]*summaryFile,
	decls map[string]*summaryDecl,
	forced map[string]bool,
) (testFileSummaryContext, bool) {
	file, fset := testFile.file, testFile.fset
	if file == nil || fset == nil {
		return testFileSummaryContext{}, false
	}
	absPath := fset.Position(file.Pos()).Filename
	filePath := relFile(b.absRoot, absPath)
	fileID := "file:" + filePath
	if files[fileID] != nil {
		return testFileSummaryContext{}, false
	}
	facts, err := b.factsFor(absPath)
	if err != nil {
		return testFileSummaryContext{}, false
	}
	loc := facts.loc
	dirs := directiveLines(file.Comments)
	fileSym := &SummarySymbol{
		ID: fileID, ParentID: pkgRec.sym.ID, Kind: "file",
		ModuleName: pkgRec.sym.ModuleName, PkgPath: p.PkgPath,
		FilePath: filePath, StartLine: 1, EndLine: loc, LOC: loc,
		IsTest: true, IsGenerated: facts.generated,
		SelfHash:   hashText(strings.Join(dirs, "\n")),
		Directives: dirs,
	}
	data.Symbols = append(data.Symbols, fileSym)
	data.ByID[fileID] = fileSym
	fileRec := &summaryFile{sym: fileSym}
	files[fileID] = fileRec
	pkgRec.files = append(pkgRec.files, fileRec)
	forced[fileID] = true
	return testFileSummaryContext{
		pkgPath:   p.PkgPath,
		module:    pkgRec.sym.ModuleName,
		file:      file,
		fset:      fset,
		fileID:    fileID,
		filePath:  filePath,
		generated: facts.generated,
		decls:     decls,
	}, true
}

func addTestFuncDecl(ctx testFileSummaryContext, d *ast.FuncDecl) {
	recv, ptr := astRecvType(d)
	canonical := testCanonicalID(ctx.pkgPath, recv, ptr, d.Name.Name)
	if canonical == "" || ctx.decls[canonical] != nil {
		return
	}
	pos := ctx.fset.Position(d.Pos())
	end := ctx.fset.Position(d.End())
	doc := ""
	docStart := 0
	if d.Doc != nil {
		doc = d.Doc.Text()
		docStart = ctx.fset.Position(d.Doc.Pos()).Line
	}
	directives := nodeDirectives(ctx.file, d, d.Doc)
	body := ""
	if d.Body != nil {
		body = printNode(d.Body)
	}
	sig := printNode(d.Type)
	sigHash := hashText(sig)
	selfHash := hashParts(sigHash, hashText(body), hashText(normalizeDoc(doc)), hashText(strings.Join(directives, "\n")))
	kind := "func"
	if recv != "" {
		kind = "method"
	}
	sym := &SummarySymbol{
		ID: canonical, ParentID: ctx.fileID, Kind: kind,
		ModuleName: ctx.module, PkgPath: ctx.pkgPath, FilePath: ctx.filePath,
		StartLine: pos.Line, EndLine: end.Line, LOC: end.Line - pos.Line + 1,
		Complexity: cyclomatic(d.Body),
		Exported:   ast.IsExported(d.Name.Name) && (recv == "" || ast.IsExported(recv)),
		SigHash:    sigHash, SelfHash: selfHash,
		IsTest: true, IsGenerated: ctx.generated,
		Doc: doc, Signature: sig, Directives: directives, DocStartLine: docStart,
	}
	ctx.decls[canonical] = &summaryDecl{
		sym: sym, recvType: recv, typeRefs: map[string]struct{}{},
	}
}

func addTestTypeSpec(ctx testFileSummaryContext, d *ast.GenDecl, ts *ast.TypeSpec) {
	canonical := "sym:" + ctx.pkgPath + "." + ts.Name.Name
	if ctx.decls[canonical] != nil {
		return
	}
	docs := make([]string, 0, 2)
	docStart := 0
	if d.Doc != nil {
		docs = append(docs, d.Doc.Text())
		docStart = ctx.fset.Position(d.Doc.Pos()).Line
	}
	if ts.Doc != nil {
		docs = append(docs, ts.Doc.Text())
		if line := ctx.fset.Position(ts.Doc.Pos()).Line; docStart == 0 || line < docStart {
			docStart = line
		}
	}
	doc := normalizeDoc(strings.Join(docs, "\n"))
	directives := nodeDirectives(ctx.file, ts, d.Doc, ts.Doc)
	sig := printNode(ts.Type)
	sigHash := hashText(sig)
	selfHash := hashParts(sigHash, hashText(doc), hashText(strings.Join(directives, "\n")))
	pos := ctx.fset.Position(ts.Pos())
	end := ctx.fset.Position(ts.End())
	sym := &SummarySymbol{
		ID: canonical, ParentID: ctx.fileID, Kind: "type",
		ModuleName: ctx.module, PkgPath: ctx.pkgPath, FilePath: ctx.filePath,
		StartLine: pos.Line, EndLine: end.Line, LOC: end.Line - pos.Line + 1,
		Exported: ast.IsExported(ts.Name.Name),
		SigHash:  sigHash, SelfHash: selfHash,
		IsTest: true, IsGenerated: ctx.generated,
		Doc: doc, Signature: sig, Directives: directives, DocStartLine: docStart,
	}
	ctx.decls[canonical] = &summaryDecl{
		sym: sym, isType: true, typeRefs: map[string]struct{}{},
	}
}

func astRecvType(d *ast.FuncDecl) (string, bool) {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return "", false
	}
	expr := d.Recv.List[0].Type
	if star, ok := expr.(*ast.StarExpr); ok {
		return astRecvName(star.X), true
	}
	return astRecvName(expr), false
}

func astRecvName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.ParenExpr:
		return astRecvName(e.X)
	case *ast.IndexExpr:
		return astRecvName(e.X)
	case *ast.IndexListExpr:
		return astRecvName(e.X)
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return ""
}

func testCanonicalID(pkgPath, recv string, ptr bool, name string) string {
	if recv == "" {
		return "sym:" + pkgPath + "." + name
	}
	if ptr {
		recv = "*" + recv
	}
	return "sym:" + pkgPath + ".(" + recv + ")." + name
}
