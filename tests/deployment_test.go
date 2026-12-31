package devflow_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"webtyp.com/command"
	"webtyp.com/deploy"
	"webtyp.com/devflow/deployment"
	"webtyp.com/gorelease"
	"webtyp.com/selfupdate"
)

func TestDeployment_SelfUpdateServer(t *testing.T) {
	dir := t.TempDir()
	deployDir, _ := filepath.Abs("../../deploy")
	selfupdateDir, _ := filepath.Abs("../../selfupdate")
	goreleaseDir, _ := filepath.Abs("../../gorelease")
	keyringDir, _ := filepath.Abs("../../keyring")
	gitDir, _ := filepath.Abs("../../git")
	appkitcDir, _ := filepath.Abs("../../appkitc")
	updateDir, _ := filepath.Abs("../../update")
	goMod := fmt.Sprintf(`module testapp

go 1.24

require (
	webtyp.com/deploy v0.2.115
	webtyp.com/selfupdate v0.0.11
	webtyp.com/gorelease v0.1.13
)

replace (
	webtyp.com/deploy => %s
	webtyp.com/selfupdate => %s
	webtyp.com/gorelease => %s
	webtyp.com/keyring => %s
	webtyp.com/git => %s
	webtyp.com/appkitc => %s
	webtyp.com/update => %s
)
`, deployDir, selfupdateDir, goreleaseDir, keyringDir, gitDir, appkitcDir, updateDir)
	// The copies on disk build with their own local replaces: a wave half published in one of them needs them here too.
	goMod += localReplaces(t, goMod, deployDir, selfupdateDir, goreleaseDir, keyringDir, gitDir, appkitcDir, updateDir)
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := deploy.Plan{Name: "myserver", Domain: "server.example.com", Target: selfupdate.Server, CI: gorelease.Actions}
	if err := deploy.Write(dir, plan); err != nil {
		t.Fatal(err)
	}
	if _, err := command.RunInDir(dir, "go", "mod", "tidy"); err != nil {
		t.Fatal(err)
	}
	d, err := deployment.Open(dir, func(...any) {})
	if err != nil {
		t.Fatalf("deployment.Open: %v", err)
	}
	if d.Target.ID() != selfupdate.Server {
		t.Errorf("got target %q, want %q", d.Target.ID(), selfupdate.Server)
	}
	if d.CI.ID() != gorelease.Actions {
		t.Errorf("got CI %q, want %q", d.CI.ID(), gorelease.Actions)
	}

	// D39: the server's SSH destination is read from the project's .env; typed once in DEPLOY, it is saved there.
	if err := os.MkdirAll(filepath.Join(dir, "web", "server"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "web", "server", "main.go"), []byte("package main\nfunc main(){}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing, err := d.Target.Check(plan, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 1 || missing[0].Fix != deploy.FixInput {
		t.Fatalf("without SERVER_SSH: want the SSH address asked first, got %+v", missing)
	}
	if err := missing[0].Accept("deploy@203.0.113.7"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, ".env")); string(got) != "SERVER_SSH=deploy@203.0.113.7\n" {
		t.Fatalf(".env = %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("SERVER_SSH=deploy@203.0.113.7\nSERVER_ADMIN=boss\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// This `ssh` stands for a server with everything in place: it notes who it was asked for and prints nothing.
	bin := t.TempDir()
	asked := filepath.Join(bin, "asked")
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\necho \"$@\" > "+asked+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, args := range [][]string{{"init"}, {"remote", "add", "origin", "https://github.com/acme/shop.git"}} {
		if _, err := command.RunInDir(dir, "git", args...); err != nil {
			t.Fatal(err)
		}
	}
	reopened, err := deployment.Open(dir, func(...any) {})
	if err != nil {
		t.Fatal(err)
	}
	missing, err = reopened.Target.Check(plan, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 0 {
		t.Fatalf("with SERVER_SSH in .env and a server that has everything: got %+v", missing)
	}
	if got, _ := os.ReadFile(asked); !strings.Contains(string(got), "-- deploy@203.0.113.7 ") {
		t.Fatalf("ssh was asked for %q, want the server of .env", got)
	}
	// A server that does not know the user is prepared as the administrator of .env.
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\necho \"$@\" > "+asked+"\necho 'Permission denied (publickey).'; exit 255\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Target.Check(plan, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(asked); !strings.Contains(string(got), "-- boss@203.0.113.7 ") {
		t.Fatalf("ssh was asked for %q, want the administrator of .env", got)
	}
}

// A module that only runs its demo has no config/ folder: it declares no deployment, which is not a compile error.
func TestDeployment_NoConfigFolderMeansNothingDeclared(t *testing.T) {
	if _, err := deployment.Open(t.TempDir(), func(...any) {}); !errors.Is(err, deploy.ErrNoPlan) {
		t.Fatalf("Open without config/ = %v, want deploy.ErrNoPlan", err)
	}
}

// localReplaces repeats, for a go.mod that replaces dirs, the "=> ../sibling" lines their own go.mod declares.
func localReplaces(t *testing.T, goMod string, dirs ...string) string {
	t.Helper()
	var out strings.Builder
	for i := 0; i < len(dirs); i++ {
		data, err := os.ReadFile(filepath.Join(dirs[i], "go.mod"))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(strings.TrimPrefix(line, "replace "))
			if len(fields) != 3 || fields[1] != "=>" || !strings.HasPrefix(fields[2], "../") {
				continue
			}
			if strings.Contains(goMod+out.String(), fields[0]+" => ") {
				continue
			}
			target := filepath.Join(dirs[i], fields[2])
			out.WriteString("replace ")
			out.WriteString(fields[0])
			out.WriteString(" => ")
			out.WriteString(target)
			out.WriteString("\n")
			dirs = append(dirs, target)
		}
	}
	return out.String()
}
