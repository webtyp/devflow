// Package deployment builds a project's deploy.Deployment from its config/deploy.go: the one place that knows
// every deploy target and CI of webtyp. webtyp/app (DEPLOY tab, MCP) and gopush both open it here.
package deployment

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"webtyp.com/command"
	"webtyp.com/deploy"
	"webtyp.com/env"
	gitmod "webtyp.com/git"
	"webtyp.com/github"
	"webtyp.com/goflare"
	"webtyp.com/gorelease"
	"webtyp.com/keyring"
	keyringauto "webtyp.com/keyring/auto"
	"webtyp.com/selfupdate"
)

const (
	vetCommand   = "go"
	vetTagsFlag  = "-tags"
	vetDeployTag = "deploy"
	vetConfigPkg = "./config/"

	lineReleased    = "✅ Release"
	lineToServer    = "→ server"
	lineNotReleased = "⚠️ not released to the server:"
	lineHowToFix    = "open the DEPLOY tab of webtyp to finish it"
)

var (
	// ErrDeclarationDoesNotCompile: config/deploy.go exists but `go vet -tags deploy ./config/` fails.
	ErrDeclarationDoesNotCompile = errors.New("config/deploy.go does not compile")
	// ErrUnknownTarget: config/deploy.go names a Target this package does not know.
	ErrUnknownTarget = errors.New("unknown deployment target")
	// ErrUnknownCI: config/deploy.go names a CI this package does not know.
	ErrUnknownCI = errors.New("unknown deployment CI")
)

// Open builds the Deployment declared in rootDir/config/deploy.go, with the person's secrets in this machine's
// keyring: their own (keyring.PersonalService, which also holds the release signing key) and the project's.
// log shows what a step needs from the person, like the code GitHub asks for on its device page (D38).
// No config/deploy.go → deploy.ErrNoPlan.
// Example: d, err := deployment.Open(".", logger)
func Open(rootDir string, log func(...any)) (deploy.Deployment, error) {
	// No declaration is not a compile error: a module that only runs its demo has no config/ at all.
	if _, err := os.Stat(filepath.Join(rootDir, deploy.DefaultFile)); err != nil {
		return deploy.Deployment{}, deploy.ErrNoPlan
	}
	if _, err := command.RunInDir(rootDir, vetCommand, "vet", vetTagsFlag, vetDeployTag, vetConfigPkg); err != nil {
		return deploy.Deployment{}, fmt.Errorf("%w: %v", ErrDeclarationDoesNotCompile, err)
	}
	plan, err := deploy.Scan(rootDir)
	if err != nil {
		return deploy.Deployment{}, err
	}
	local, err := Local(rootDir)
	if err != nil {
		return deploy.Deployment{}, err
	}

	var target deploy.Target
	switch plan.Target {
	case goflare.Worker:
		target, err = goflare.NewTarget(goflare.TargetConfig{Personal: keyringauto.OpenKeyring(keyring.PersonalService), RootDir: rootDir})
	case selfupdate.Server:
		// D39: the server's SSH destination is configuration in the project's .env (SERVER_SSH), never compiled in.
		dotEnv := filepath.Join(rootDir, selfupdate.FileEnv)
		serverSSH, _ := env.LookupAt(selfupdate.EnvServerSSH, dotEnv)
		repo, _ := gitmod.OriginRepo(rootDir) // "" without a github.com origin: Provision answers ErrNoRepo
		target, err = selfupdate.NewTarget(selfupdate.TargetConfig{
			RootDir:       rootDir,
			Store:         local,
			Repo:          repo,
			ServerSSH:     serverSSH,
			SaveServerSSH: func(v string) error { return env.WriteAt(selfupdate.EnvServerSSH, v, dotEnv) },
			Log:           log,
		})
	default:
		return deploy.Deployment{}, fmt.Errorf("%w %q (available: %s, %s)", ErrUnknownTarget, plan.Target, goflare.Worker, selfupdate.Server)
	}
	if err != nil {
		return deploy.Deployment{}, err
	}

	var ci deploy.CI
	switch plan.CI {
	case github.Actions:
		ci, err = github.New(github.Config{RootDir: rootDir, Runner: github.ExecRunner{}})
	case gorelease.Local:
		var signing gorelease.KeyStore
		if signing, err = gorelease.OpenKeyStore(keyringauto.Provider()); err == nil {
			ci, err = gorelease.NewCI(gorelease.CIConfig{RootDir: rootDir, KeyStore: signing, GitHub: &gitmod.GitHub{}, Log: log})
		}
	default:
		return deploy.Deployment{}, fmt.Errorf("%w %q (available: %s, %s)", ErrUnknownCI, plan.CI, github.Actions, gorelease.Local)
	}
	if err != nil {
		return deploy.Deployment{}, err
	}

	d := deploy.Deployment{Plan: plan, Local: local}
	d.Target, d.CI = target, ci
	return d, nil
}

// Local is the project's own keyring (named after its Go module) seen as a deploy.Destination:
// write-only, it only says whether a key exists.
// Example: local, err := deployment.Local("."); missing, err := deploy.LocalMissing(plan, local)
func Local(rootDir string) (deploy.Destination, error) {
	kr, err := keyringauto.OpenForModule(rootDir)
	if err != nil {
		return nil, err
	}
	return keyringDestination{kr: kr}, nil
}

type keyringDestination struct{ kr *keyring.Keyring }

func (k keyringDestination) Has(key string) (bool, error) {
	_, err := k.kr.Get(key)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, keyring.ErrNotFound) {
		return false, nil
	}
	return false, err
}

func (k keyringDestination) Put(key, value string) error { return k.kr.Set(key, value) }

// ReleaseToServer is what gopush runs in a project after pushing its tag (D37): it opens the project's Deployment
// and hands it to ToServer; log shows the person what a step needs from them. A project without config/deploy.go
// has nothing to release: "", nil.
// Example (cmd/gopush): goHandler.SetServerRelease(deployment.ReleaseToServer(logger))
func ReleaseToServer(log func(...any)) func(rootDir string) (string, error) {
	return func(rootDir string) (string, error) {
		d, err := Open(rootDir, log)
		if errors.Is(err, deploy.ErrNoPlan) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		return ToServer(d)
	}
}

// ToServer releases the tag at HEAD to the app's own server when the plan is self-hosted and published from this
// machine (Target selfupdate.Server, CI gorelease.Local); the server's supervisor applies it. Any other plan → "", nil.
// When all it lacks are automatic fixes (the GitHub permission to push images, D38), it provisions them first.
// When something else is missing, nothing is released and the line names it: the code is already published, so
// that is not an error.
// Example: line, err := deployment.ToServer(d) // "✅ Release v1.2.0 → server"
func ToServer(d deploy.Deployment) (string, error) {
	if d.Plan.Target != selfupdate.Server || d.Plan.CI != gorelease.Local {
		return "", nil
	}
	missing, err := d.Check()
	if err != nil {
		return "", err
	}
	if len(missing) > 0 && allAutomatic(missing) {
		if err := d.Provision(); errors.Is(err, selfupdate.ErrNoInstallRule) || errors.Is(err, selfupdate.ErrNoServerSSH) || errors.Is(err, selfupdate.ErrNoRepo) {
			// only a person can give this (D39): the code is published, so gopush succeeds and names the step
			return fmt.Sprintf("%s %v", lineNotReleased, err), nil
		} else if err != nil {
			return "", err
		}
	}
	run, err := d.Release()
	if errors.Is(err, deploy.ErrNotReady) {
		return fmt.Sprintf("%s %v; %s", lineNotReleased, err, lineHowToFix), nil
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s %s %s", lineReleased, run.ID, lineToServer), nil
}

func allAutomatic(missing []deploy.Missing) bool {
	for _, m := range missing {
		if m.Fix != deploy.FixAutomatic {
			return false
		}
	}
	return true
}
