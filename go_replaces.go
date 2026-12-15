package devflow

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"webtyp.com/command"
)

// SetKeepReplaces lets a publish that creates a tag go ahead although go.mod still replaces a module that is not
// published (gopush --keep-replaces). Replaces of published modules are always reconciled.
func (g *Go) SetKeepReplaces(keep bool) { g.keepReplaces = keep }

// pinRequire drops any local replace for module and pins its require to version in dir's go.mod.
func pinRequire(dir, module, version string) error {
	_, err := command.RunInDir(dir, "go", "mod", "edit", "-dropreplace="+module, "-require="+module+"@"+version)
	return err
}

// reconcileOwnReplaces makes this module's own go.mod publishable before a tag is created.
//
// A module whose go.mod keeps a local replace of another ecosystem module would be tagged in a state that only
// builds on this machine, and its requires would still name the versions from before the change that needs them.
// The cascade already drops a dependent's replace when the dependency is published; this covers the module being
// published itself, which the cascade skips whenever it has uncommitted work.
//
//   - the replaced module is published (clean tree, HEAD tagged, tag pushed): the replace is dropped and the module is
//     required at that tag, then go mod tidy rewrites go.sum;
//   - it is not published: the publish is refused naming it, unless KeepReplaces says to go ahead;
//   - a replace to this module's own directory ("=> ./", a subpackage's go.mod) is not another module's: it stays.
func (g *Go) reconcileOwnReplaces() error {
	root, err := filepath.Abs(g.rootDir)
	if err != nil {
		return err
	}

	type pin struct{ dir, file, module, tag string }
	var pins []pin
	var unpublished []string
	for _, dir := range append([]string{root}, findSubModuleDirs(root)...) {
		file, _ := filepath.Rel(root, filepath.Join(dir, "go.mod"))
		gomod := &GoModHandler{}
		gomod.SetRootDir(dir)
		entries, err := gomod.GetReplacePaths()
		if err != nil {
			return fmt.Errorf("%s replaces could not be read: %w", file, err)
		}
		for _, e := range entries {
			if e.LocalPath == root || strings.HasPrefix(e.LocalPath, root+string(filepath.Separator)) {
				continue // the repo's own module (tests/go.mod: "=> ..") is not another module
			}
			tag, why := publishedTag(e.LocalPath)
			if why != "" {
				unpublished = append(unpublished, e.ModulePath+" in "+file+" ("+why+")")
				continue
			}
			pins = append(pins, pin{dir, file, e.ModulePath, tag})
		}
	}

	if len(unpublished) > 0 && !g.keepReplaces {
		return fmt.Errorf("go.mod replaces modules that are not published: %s — publish them first, or pass --keep-replaces to tag knowing the go.mod only builds here",
			strings.Join(unpublished, ", "))
	}

	tidy := map[string]bool{}
	for _, p := range pins {
		if err := pinRequire(p.dir, p.module, p.tag); err != nil {
			return fmt.Errorf("%s could not pin %s at %s: %w", p.file, p.module, p.tag, err)
		}
		g.log(p.file+":", p.module, "required at", p.tag, "(local replace dropped)")
		tidy[p.dir] = true
	}
	for _, dir := range append([]string{root}, findSubModuleDirs(root)...) {
		if !tidy[dir] {
			continue
		}
		// GOPROXY=direct: a tag created minutes ago is not in the module proxy yet.
		cmd := command.Exec("go", "mod", "tidy")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOPROXY=direct", "GOFLAGS=-mod=mod")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("go mod tidy failed in %s after pinning replaced modules: %w\n%s", dir, err, out)
		}
	}
	return nil
}

// publishedTag reports the tag the module in dir is published at: its tree is clean, HEAD carries a tag and that
// tag exists on origin. why is empty when it is; otherwise it says what is missing.
func publishedTag(dir string) (tag, why string) {
	git := func(args ...string) (string, error) {
		cmd := command.Exec("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	if status, err := git("status", "--porcelain"); err != nil || status != "" {
		return "", "uncommitted work"
	}
	prefix, _ := git("rev-parse", "--show-prefix")
	tagsOut, err := git("tag", "--points-at", "HEAD")
	if err != nil || tagsOut == "" {
		return "", "HEAD has no tag"
	}
	var fullTag string
	for _, line := range strings.Split(tagsOut, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if prefix == "" {
			if strings.Contains(t, "/") {
				continue
			}
			if strings.HasPrefix(t, "v") {
				fullTag = t
				break
			}
			if fullTag == "" {
				fullTag = t
			}
		} else if strings.HasPrefix(t, prefix) {
			rest := strings.TrimPrefix(t, prefix)
			if !strings.Contains(rest, "/") {
				fullTag = t
				break
			}
		}
	}
	if fullTag == "" {
		if prefix != "" {
			return "", "HEAD has no " + prefix + " tag"
		}
		return "", "HEAD has no tag"
	}
	if remote, err := git("ls-remote", "--tags", "origin", fullTag); err != nil || remote == "" {
		return "", "tag " + fullTag + " is not pushed"
	}
	return strings.TrimPrefix(fullTag, prefix), ""
}
