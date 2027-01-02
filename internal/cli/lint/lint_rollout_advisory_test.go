package lint

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/linter/seo"
)

// A row's Advisory names the rules that never report an error. That is the
// rule's doing, not the row's, so it is read here from every place the source
// reports the rule: advisory is a rule reported only with a severity written
// out as a warning or info. A severity computed elsewhere counts as one that
// can be an error, so a rule is never taken for advisory by mistake.
//
// Both directions fail: a rule marked advisory that can report an error would
// gate unannounced, and one that is not marked is announced by `forge project
// upgrade` as gating although it never does.
func TestAdvisoryRulesNeverReportAnError(t *testing.T) {
	reported := reportedSeverities(t, moduleRootForTest(t))
	// The SEO lane takes its severities from siteaudit's catalog at run time.
	for _, r := range seo.AdvisoryRuleIDs() {
		reported[r] = []string{"warning"}
	}
	checked := 0
	for _, g := range slices.Concat(shippedRules, newRules) {
		for _, r := range g.Advisory {
			if !slices.Contains(g.Rules, r) {
				t.Errorf("%s is Advisory in a row that does not declare it", r)
			}
		}
		if g.Grace == nil {
			continue // no window ends, so nothing is announced
		}
		for _, r := range g.Rules {
			sevs := reported[r]
			onlyWarns := len(sevs) > 0 && !slices.ContainsFunc(sevs, func(s string) bool { return s != "warning" })
			if onlyWarns {
				checked++
			}
			switch marked := slices.Contains(g.Advisory, r); {
			case marked && !onlyWarns:
				t.Errorf("%s is Advisory, but the source does not show that it only ever warns (it reports: %v): take it out of Advisory, or write its severity out where it is reported", r, sevs)
			case !marked && onlyWarns:
				t.Errorf("%s only ever warns: add it to its row's Advisory, or `forge project upgrade` announces that it starts to gate", r)
			}
		}
	}
	if checked == 0 {
		t.Error("no rule with a warning window was seen to only warn: the source was not read")
	}
}

// A bump that ends the window of an advisory rule starts nothing: the rule
// warns on both sides. Every real row, across every pair of releases its
// window separates.
func TestAnAdvisoryRuleNeverStartsToGate(t *testing.T) {
	withPreviousPin(t, "")
	table := map[string]ruleRollout{
		rolloutRule:     {IntroducedIn: "v1.0.0", GatesFrom: "v1.0.1", Advisory: true},
		"gating-beside": {IntroducedIn: "v1.0.0", GatesFrom: "v1.0.1"},
	}
	if got := rulesStartingToGate(table, pinnedCfg("v1.0.0", nil), "v1.0.0", "v1.0.1"); len(got) != 1 || got[0].Rule != "gating-beside" {
		t.Errorf("got %+v, want only the rule that can report an error", got)
	}
	advisory := 0
	for rule, ro := range lintRollouts {
		if ro.GatesFrom == "" {
			continue
		}
		if ro.Advisory {
			advisory++
		}
		got := RulesStartingToGate(pinnedCfg(ro.IntroducedIn, nil), ro.IntroducedIn, ro.GatesFrom)
		if listed := slices.ContainsFunc(got, func(g GatingRule) bool { return g.Rule == rule }); listed == ro.Advisory {
			t.Errorf("%s, %s to %s: starts gating = %v, want %v", rule, ro.IntroducedIn, ro.GatesFrom, listed, !ro.Advisory)
		}
	}
	if advisory == 0 {
		t.Error("no row with a warning window is advisory: this test checked nothing")
	}
}

// reportedSeverities maps each rule ID to what the non-test Go source under
// root reports it with: "warning" (info included), "error", or "unknown" for a
// severity that is not written out beside the rule.
func reportedSeverities(t *testing.T, root string) map[string][]string {
	t.Helper()
	type pkgFile struct {
		dir  string
		file *ast.File
	}
	var files []pkgFile
	consts := map[string]string{} // "<dir>\x00<name>" and "<package>.<name>" -> value
	fset := token.NewFileSet()
	for _, top := range []string{"internal/cli/lint", "internal/linter", "internal/lint", "internal/codegen", "internal/commitpolicy", "internal/contractcheck", "pkg/dbanalyze", "pkg/release"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() && d.Name() == "testdata" {
				if err == nil {
					err = filepath.SkipDir
				}
				return err
			}
			if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			dir := filepath.Dir(p)
			files = append(files, pkgFile{dir, f})
			for _, decl := range f.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok || gd.Tok != token.CONST {
					continue
				}
				for _, spec := range gd.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, name := range vs.Names {
						if i < len(vs.Values) {
							if v, ok := stringLit(vs.Values[i]); ok {
								consts[dir+"\x00"+name.Name] = v
								consts[f.Name.Name+"."+name.Name] = v
							}
						}
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	out := map[string][]string{}
	for _, pf := range files {
		ruleOf := func(e ast.Expr) string {
			var v string
			switch e := e.(type) {
			case *ast.BasicLit:
				v, _ = stringLit(e)
			case *ast.Ident:
				v = consts[pf.dir+"\x00"+e.Name]
			case *ast.SelectorExpr:
				if x, ok := e.X.(*ast.Ident); ok {
					v = consts[x.Name+"."+e.Sel.Name]
				}
			}
			if _, declared := lintRollouts[v]; !declared {
				return ""
			}
			return v
		}
		ast.Inspect(pf.file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CompositeLit:
				rule, sev := "", "unknown"
				for _, el := range n.Elts {
					kv, ok := el.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					switch k, _ := kv.Key.(*ast.Ident); {
					case k == nil:
					case strings.EqualFold(k.Name, "rule"):
						rule = ruleOf(kv.Value)
					case strings.EqualFold(k.Name, "severity"):
						if s := severityOf(kv.Value); s != "" {
							sev = s
						}
					}
				}
				if rule != "" {
					out[rule] = append(out[rule], sev)
				}
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
					if x, ok := sel.X.(*ast.Ident); ok && x.Name == "fmt" {
						return true // the rule's name in a message
					}
				}
				rule, sev := "", "unknown"
				for _, a := range n.Args {
					if r := ruleOf(a); r != "" {
						rule = r
					} else if s := severityOf(a); s != "" {
						sev = s
					}
				}
				if rule != "" {
					out[rule] = append(out[rule], sev)
				}
			}
			return true
		})
	}
	return out
}

func stringLit(e ast.Expr) (string, bool) {
	bl, ok := e.(*ast.BasicLit)
	if !ok || bl.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(bl.Value)
	return v, err == nil
}

// severityOf is the severity e writes out (lintSevWarning,
// finding.SeverityError, "warning"), or "" when it names none.
func severityOf(e ast.Expr) string {
	var name string
	switch e := e.(type) {
	case *ast.Ident:
		name = e.Name
	case *ast.SelectorExpr:
		name = e.Sel.Name
	case *ast.BasicLit:
		if v, ok := stringLit(e); ok {
			name = "Severity" + v
		}
	}
	name = strings.ToLower(name)
	switch {
	case !strings.HasPrefix(name, "severity") && !strings.HasPrefix(name, "lintsev"):
		return ""
	case strings.HasSuffix(name, "error"):
		return "error"
	case strings.HasSuffix(name, "warning"), strings.HasSuffix(name, "warn"), strings.HasSuffix(name, "info"):
		return "warning"
	}
	return ""
}
