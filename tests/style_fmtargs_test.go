package devflow_test

import (
	"strings"
	"testing"
)

// fmtArgsModule is a module that passes arg to a stand-in of webtyp.com/fmt (replace), so no network is needed.
func fmtArgsModule(arg string) map[string]string {
	return map[string]string{
		"go.mod":         "module example.com/styletest\n\ngo 1.20\n\nrequire webtyp.com/fmt v0.0.0\n\nreplace webtyp.com/fmt => ./fakefmt\n",
		"fakefmt/go.mod": "module webtyp.com/fmt\n\ngo 1.20\n",
		"fakefmt/fmt.go": "package fmt\n\nfunc Sprintf(format string, args ...any) string { return format }\n",
		"main.go": "package main\n\nimport \"webtyp.com/fmt\"\n\ntype Role string\n\nfunc main() {\n\tr := Role(\"user\")\n\tprintln(fmt.Sprintf(\"%s\", " +
			arg + "))\n}\n",
	}
}

// A named type without String() comes out of webtyp/fmt as an empty text, so the style step refuses it.
func TestStyle_NamedTypeGivenToFmtFails(t *testing.T) {
	summary, console := runStyleFiles(t, fmtArgsModule("r"))
	if !strings.Contains(summary, "style ❌") || !strings.Contains(console, "convert it") {
		t.Fatalf("want the style step to fail saying what to do, summary: %q\nconsole:\n%s", summary, console)
	}
}

func TestStyle_ConvertedNamedTypePasses(t *testing.T) {
	summary, console := runStyleFiles(t, fmtArgsModule("string(r)"))
	if !strings.Contains(summary, "style ✅") {
		t.Fatalf("a converted value must pass, summary: %q\nconsole:\n%s", summary, console)
	}
}
