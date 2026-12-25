package deadcodeguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"runtime"
	"strings"
	"sync"

	"golang.org/x/tools/go/packages"

	"github.com/reliant-labs/forge/internal/goexec"
)

// loadForScan loads one target OS: every package of the module with its
// syntax and types, tests included. go list only names the packages and their
// files; the type check is typeCheck's.
//
// Nothing here reads export data. go list compiles every package whose export
// data is not in the build cache, for each target OS, so the scan's time
// followed the state of the cache: 41s with everything cached, 19 minutes
// with nothing, 6 after one embedded template changed (four cores).
//
// Any error refuses the scan, in the module or below it: a package that does
// not type-check has uses the rules cannot see.
func loadForScan(root, judgePrefix string, extraEnv []string) ([]*packages.Package, error) {
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles |
			packages.NeedImports | packages.NeedDeps | packages.NeedModule | packages.NeedTypesSizes,
		Dir: root,
		Env: goexec.Env(),
		// Tests must be loaded: "written only by tests" is half the
		// phantom-field verdict, and a scan that cannot see test files
		// would report a legitimately test-driven field identically to
		// a dead one.
		Tests: true,
	}
	if len(extraEnv) > 0 {
		cfg.Env = append(os.Environ(), extraEnv...)
	}
	pkgs, err := packages.Load(cfg, "./...")
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", root, err)
	}
	if len(pkgs) == 0 {
		return nil, fmt.Errorf("loaded 0 packages from %s — a scan that sees nothing passes everything", root)
	}

	// The module's own packages, as go list names them: what ./... matched,
	// and any other package of the main module. Never decided by comparing
	// file paths, which differ when root is reached through a symlink.
	own := map[*packages.Package]bool{}
	for _, p := range pkgs {
		own[p] = true
	}
	var order []*packages.Package // dependencies first
	var loadErrs []string
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		order = append(order, p)
		if p.Module != nil && p.Module.Main {
			own[p] = true
		}
		for _, e := range p.Errors {
			loadErrs = append(loadErrs, fmt.Sprintf("%s: %v", p.ID, e))
		}
		if !own[p] && strings.HasPrefix(p.PkgPath, judgePrefix) {
			loadErrs = append(loadErrs, fmt.Sprintf("%s: judged, but not a package of the module at %s: its function bodies would go unread", p.ID, root))
		}
	})
	if len(loadErrs) == 0 {
		loadErrs = typeCheck(order, own)
	}
	if len(loadErrs) > 0 {
		return nil, fmt.Errorf("package load (%s) reported %d error(s); the analysis would be unsound:\n  %s",
			strings.Join(extraEnv, " "), len(loadErrs), strings.Join(loadErrs[:min(len(loadErrs), 10)], "\n  "))
	}
	return pkgs, nil
}

// checked is one package's type check: what its importers wait for.
type checked struct {
	done  chan struct{}
	types *types.Package
	errs  []string
}

// typeCheck type-checks order (dependencies first) from source and returns
// every error, a dependency's before its importers'. It fills in Fset, Syntax,
// Types and TypesInfo of the packages in own.
//
// Of a dependency only the declarations are checked (IgnoreFuncBodies): its
// bodies cannot name a field of the module's internal packages. Its syntax is
// garbage as soon as it is checked, which is what bounds the memory.
func typeCheck(order []*packages.Package, own map[*packages.Package]bool) []string {
	fset := token.NewFileSet()
	files := &fileCache{fset: fset, files: map[string]*parsedFile{}}
	results := make(map[*packages.Package]*checked, len(order))
	for _, p := range order {
		results[p] = &checked{done: make(chan struct{})}
	}
	cpu := make(chan struct{}, runtime.GOMAXPROCS(0))
	for _, p := range order {
		go func() {
			r := results[p]
			defer close(r.done)
			for _, imp := range p.Imports {
				<-results[imp].done
			}
			cpu <- struct{}{}
			defer func() { <-cpu }()
			r.check(p, own[p], files, results)
		}()
	}
	var errs []string
	for _, p := range order {
		<-results[p].done
		errs = append(errs, results[p].errs...)
	}
	return errs
}

func (r *checked) check(p *packages.Package, own bool, files *fileCache, results map[*packages.Package]*checked) {
	if p.PkgPath == "unsafe" {
		r.types = types.Unsafe
		return
	}
	fail := func(err error) { r.errs = append(r.errs, fmt.Sprintf("%s: %v", p.ID, err)) }

	var syntax []*ast.File
	for _, name := range p.CompiledGoFiles {
		f, err := files.parse(name, own)
		if err != nil {
			fail(err)
		}
		if f != nil {
			syntax = append(syntax, f)
		}
	}

	conf := &types.Config{
		IgnoreFuncBodies: !own,
		Sizes:            p.TypesSizes,
		Error:            fail,
		Importer: importerFunc(func(path string) (*types.Package, error) {
			if path == "unsafe" {
				return types.Unsafe, nil
			}
			imp := p.Imports[path]
			if imp == nil {
				return nil, fmt.Errorf("go list named no package for the import %q", path)
			}
			return results[imp].types, nil
		}),
	}
	if p.Module != nil && p.Module.GoVersion != "" {
		conf.GoVersion = "go" + p.Module.GoVersion
	}
	var info *types.Info
	if own {
		info = &types.Info{
			Types:      map[ast.Expr]types.TypeAndValue{},
			Defs:       map[*ast.Ident]types.Object{},
			Uses:       map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
		}
	}
	r.types = types.NewPackage(p.PkgPath, p.Name)
	if err := types.NewChecker(conf, files.fset, r.types, info).Files(syntax); err != nil && len(r.errs) == 0 {
		fail(err)
	}
	if !own {
		return
	}
	p.Fset, p.Syntax, p.Types, p.TypesInfo = files.fset, syntax, r.types, info
	if len(r.errs) == 0 {
		for _, fn := range unreadBodies(syntax, info) {
			fail(fmt.Errorf("%s: the body of %s was not type-checked", files.fset.Position(fn.Pos()), fn.Name.Name))
		}
	}
}

// unreadBodies returns the functions whose body holds names but none that info
// resolves: the type check skipped it, so the scan would see no use in it.
func unreadBodies(syntax []*ast.File, info *types.Info) []*ast.FuncDecl {
	var out []*ast.FuncDecl
	for _, f := range syntax {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			names, resolved := false, false
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name != "_" {
					names = true
					_, def := info.Defs[id]
					_, use := info.Uses[id]
					resolved = resolved || def || use
				}
				return !resolved
			})
			if names && !resolved {
				out = append(out, fd)
			}
		}
	}
	return out
}

type importerFunc func(path string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }

// fileCache parses each file of the module once per load: a package and its
// test variant ("p" and "p [p.test]") share their non-test files.
type fileCache struct {
	fset  *token.FileSet
	mu    sync.Mutex
	files map[string]*parsedFile
}

type parsedFile struct {
	once sync.Once
	file *ast.File
	err  error
}

func (c *fileCache) parse(name string, own bool) (*ast.File, error) {
	if !own {
		return parser.ParseFile(c.fset, name, nil, parser.SkipObjectResolution)
	}
	c.mu.Lock()
	pf := c.files[name]
	if pf == nil {
		pf = &parsedFile{}
		c.files[name] = pf
	}
	c.mu.Unlock()
	pf.once.Do(func() {
		// Comments: ast.IsGenerated reads them.
		pf.file, pf.err = parser.ParseFile(c.fset, name, nil, parser.AllErrors|parser.ParseComments|parser.SkipObjectResolution)
	})
	return pf.file, pf.err
}
