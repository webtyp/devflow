package devflow_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
)
`, deployDir, selfupdateDir, goreleaseDir, keyringDir, gitDir)
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := deploy.Plan{Name: "myserver", Domain: "server.example.com", Target: selfupdate.Server, CI: gorelease.Local}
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
	if d.CI.ID() != gorelease.Local {
		t.Errorf("got CI %q, want %q", d.CI.ID(), gorelease.Local)
	}
}

// A module that only runs its demo has no config/ folder: it declares no deployment, which is not a compile error.
func TestDeployment_NoConfigFolderMeansNothingDeclared(t *testing.T) {
	if _, err := deployment.Open(t.TempDir(), func(...any) {}); !errors.Is(err, deploy.ErrNoPlan) {
		t.Fatalf("Open without config/ = %v, want deploy.ErrNoPlan", err)
	}
}
