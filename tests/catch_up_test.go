package devflow_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"webtyp.com/devflow"
	gitmod "webtyp.com/git"
)

// catchUpRepo makes a committed module tagged tag that requires the given siblings at v0.0.1.
func catchUpRepo(t *testing.T, root, name, tag string, requires ...string) string {
	t.Helper()
	dir := testWriteModule(t, root, name, requires...)
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "a"}, {"tag", tag}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

func bumpList(bumps []gitmod.DepBump) string {
	var out []string
	for _, b := range bumps {
		out = append(out, strings.TrimPrefix(b.ModulePath, "github.com/test/")+"@"+b.NewVersion)
	}
	return strings.Join(out, " ")
}

// Each module is visited once and receives every new version together: the ones tagged long ago and the one its
// own dependency publishes during this run.
func TestCatchUp_EachModuleOnceWithAllItsNewVersions(t *testing.T) {
	root := t.TempDir()
	base := catchUpRepo(t, root, "base", "v0.2.0")
	catchUpRepo(t, root, "other", "v0.3.0")
	catchUpRepo(t, root, "mid", "v0.0.1", "base")
	catchUpRepo(t, root, "top", "v0.0.1", "mid", "other")

	g := newCascadeHandler(t, base)
	var mu sync.Mutex
	visits := map[string][]string{}
	g.SetCascadeProcessFn(func(node devflow.CascadeNode, bumps []gitmod.DepBump, _ string) (devflow.CascadeOutcome, error) {
		mu.Lock()
		defer mu.Unlock()
		visits[node.ModulePath] = append(visits[node.ModulePath], bumpList(bumps))
		return devflow.CascadeOutcome{Status: devflow.CascadeStatusPublished, Version: "v0.0.2"}, nil
	})
	t.Cleanup(func() { g.SetCascadeProcessFn(nil) })

	if err := g.CatchUp(root); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"github.com/test/mid": "base@v0.2.0", "github.com/test/top": "mid@v0.0.2 other@v0.3.0"}
	for mod, bumps := range want {
		if got := visits[mod]; len(got) != 1 || got[0] != bumps {
			t.Errorf("%s: visits %q, want exactly one with %q", mod, got, bumps)
		}
	}
	if len(visits) != len(want) {
		t.Errorf("only the modules that are behind are processed, got %v", visits)
	}
}

func TestCatchUp_UncommittedWorkAndLocalReplaceAreLeftAlone(t *testing.T) {
	root := t.TempDir()
	base := catchUpRepo(t, root, "base", "v0.2.0")
	dirty := catchUpRepo(t, root, "dirty", "v0.0.1", "base")
	replaced := testWriteModule(t, root, "replaced", "base")
	gomod := filepath.Join(replaced, "go.mod")
	data, _ := os.ReadFile(gomod)
	os.WriteFile(gomod, append(data, "\nreplace github.com/test/base => ../base\n"...), 0o644)
	os.WriteFile(filepath.Join(dirty, "wip.go"), []byte("package dirty\n"), 0o644)
	before, _ := os.ReadFile(filepath.Join(dirty, "go.mod"))

	g := newCascadeHandler(t, base)
	g.SetCascadeProcessFn(nil)
	err := g.CatchUp(root)
	if err == nil || !strings.Contains(err.Error(), "left behind: 1") {
		t.Errorf("the dirty module stays behind and the error says so, got %v", err)
	}
	if after, _ := os.ReadFile(filepath.Join(dirty, "go.mod")); string(after) != string(before) {
		t.Errorf("a module with uncommitted work must not be written, got:\n%s", after)
	}
	if after, _ := os.ReadFile(gomod); !strings.Contains(string(after), "replace github.com/test/base") {
		t.Errorf("a local replace is work in progress and must stay, got:\n%s", after)
	}
}

func TestParseGoPushArgs_CatchUpTakesNoMessage(t *testing.T) {
	if opts, err := devflow.ParseGoPushArgs([]string{"--catch-up"}); err != nil || !opts.CatchUp {
		t.Errorf("--catch-up: %+v, %v", opts, err)
	}
	if _, err := devflow.ParseGoPushArgs([]string{"--catch-up", "deps"}); err == nil {
		t.Error("a message with --catch-up must be refused")
	}
}
