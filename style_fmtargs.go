package devflow

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
)

const (
	fmtModule = "webtyp.com/fmt"
	// errUnprintableArg: webtyp/fmt ships no reflect, so it cannot read the value behind a named type.
	errUnprintableArg = "webtyp/fmt cannot write a %s: it has no String() method, so the whole text comes out empty or as \"type not supported\"; convert it (string(x), int(x)) or give the type a String() method"
)

var fmtArgsAnalyzer = &analysis.Analyzer{
	Name: "fmtargs",
	Doc:  "forbids passing webtyp.com/fmt a named number, string or bool that has no String() method",
	Run:  runFmtArgs,
}

func runFmtArgs(pass *analysis.Pass) (any, error) {
	if strings.HasPrefix(pass.Pkg.Path(), fmtModule) {
		return nil, nil // fmt tests what it does with these values
	}
	for _, f := range pass.Files {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var id *ast.Ident
			switch fun := call.Fun.(type) {
			case *ast.SelectorExpr:
				id = fun.Sel
			case *ast.Ident:
				id = fun
			default:
				return true
			}
			fn, ok := pass.TypesInfo.Uses[id].(*types.Func)
			if !ok || fn.Pkg() == nil || fn.Pkg().Path() != fmtModule {
				return true
			}
			sig := fn.Type().(*types.Signature)
			for i, arg := range call.Args {
				if !takesAnyValue(sig, i) {
					continue
				}
				if t := pass.TypesInfo.TypeOf(arg); unprintable(t) {
					pass.Reportf(arg.Pos(), errUnprintableArg, types.TypeString(t, types.RelativeTo(pass.Pkg)))
				}
			}
			return true
		})
	}
	return nil, nil
}

// takesAnyValue reports whether argument i goes to a parameter declared any (or ...any).
func takesAnyValue(sig *types.Signature, i int) bool {
	n := sig.Params().Len()
	if n == 0 {
		return false
	}
	var t types.Type
	switch {
	case sig.Variadic() && i >= n-1:
		slice, ok := sig.Params().At(n - 1).Type().(*types.Slice)
		if !ok {
			return false
		}
		t = slice.Elem()
	case i < n:
		t = sig.Params().At(i).Type()
	default:
		return false
	}
	iface, ok := t.Underlying().(*types.Interface)
	return ok && iface.Empty()
}

func unprintable(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return false
	}
	if _, basic := named.Underlying().(*types.Basic); !basic {
		return false
	}
	methods := types.NewMethodSet(named)
	for i := 0; i < methods.Len(); i++ {
		if name := methods.At(i).Obj().Name(); name == "String" || name == "Error" {
			return false
		}
	}
	return true
}
