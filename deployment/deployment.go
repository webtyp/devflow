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

	lineReleased     = "✅ Release"
	lineToServer     = "installed on the server"
	lineNotReleased  = "⚠️ not released to the server:"
	lineNotInstalled = "⚠️ published but not installed on the server:"
	lineHowToFix     = "open the DEPLOY tab of webtyp to finish it"
	lineMode         = "deployment mode:"
	lineWaiting      = "waiting for GitHub to build and sign"
)

// KeyGitHubServerToken is the entry of the person's keyring with the GitHub token DEPLOY hands to a new server.
const KeyGitHubServerToken = "github_packages_token"

var (
	// ErrDeclarationDoesNotCompile: config/deploy.go exists but `go vet -tags deploy ./config/` fails.
	ErrDeclarationDoesNotCompile = errors.New("config/deploy.go does not compile")
	// ErrUnknownTarget: config/deploy.go names a Target this package does not know.
	ErrUnknownTarget = errors.New("unknown deployment target")
	// ErrUnknownCI: config/deploy.go names a CI this package does not know.
	ErrUnknownCI = errors.New("unknown deployment CI")
	// ErrUnknownSecretMaker: a Created secret names a CreatedBy this package does not know.
	ErrUnknownSecretMaker = errors.New("unknown secret maker")
	// ErrServerNotReady: this computer sends the version itself and the server could not take it, so nothing is published.
	ErrServerNotReady = errors.New("nothing was published: the server cannot take a version from this computer now")
	// ErrNotOnServer: the version is published (its code is already pushed) but the server does not run it.
	ErrNotOnServer = errors.New("the version is published but the server does not run it")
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
	status, err := ReadMode(rootDir)
	if err != nil {
		return deploy.Deployment{}, err
	}
	plan.CI = status.Mode.ci // who builds is the mode's, not config/deploy.go's
	local, err := Local(rootDir)
	if err != nil {
		return deploy.Deployment{}, err
	}

	var target deploy.Target
	var ci deploy.CI
	switch plan.Target {
	case goflare.Worker:
		target, err = goflare.NewTarget(goflare.TargetConfig{Personal: keyringauto.OpenKeyring(keyring.PersonalService), RootDir: rootDir})
	case selfupdate.Server:
		// D39: the server's SSH destination is configuration in the project's .env (SERVER_SSH), never compiled in.
		dotEnv := filepath.Join(rootDir, selfupdate.FileEnv)
		serverSSH, _ := env.LookupAt(selfupdate.EnvServerSSH, dotEnv)
		serverAdmin, _ := env.LookupAt(selfupdate.EnvServerAdmin, dotEnv)
		lanAddress, _ := env.LookupAt(selfupdate.EnvLANAddress, dotEnv)
		personal := keyringauto.OpenKeyring(keyring.PersonalService)
		dnsToken, makerErr := goflare.NewDNSTokenMaker(goflare.ZoneTokenConfig{Personal: personal})
		if makerErr != nil {
			return deploy.Deployment{}, makerErr
		}
		cfg := selfupdate.TargetConfig{
			RootDir:         rootDir,
			Store:           local,
			Repo:            repoOf(rootDir),
			ServerSSH:       serverSSH,
			SaveServerSSH:   func(v string) error { return env.WriteAt(selfupdate.EnvServerSSH, v, dotEnv) },
			ServerAdmin:     serverAdmin,
			SaveServerAdmin: func(v string) error { return env.WriteAt(selfupdate.EnvServerAdmin, v, dotEnv) },
			LANAddress:      lanAddress,
			GitHubToken:     func() (string, error) { return keyOrEmpty(personal, KeyGitHubServerToken) },
			SaveGitHubToken: func(v string) error { return personal.Set(KeyGitHubServerToken, v) },
			DNSTokenMaker:   dnsToken,
			Log:             log,
		}
		if status.Mode.buildsHere() {
			key, keyErr := publisherKeyOf(personal)
			if keyErr != nil {
				return deploy.Deployment{}, keyErr
			}
			build, buildErr := gorelease.NewLocalBuild(gorelease.LocalBuildConfig{RootDir: rootDir, PrivateKey: key.private, Log: log})
			if buildErr != nil {
				return deploy.Deployment{}, buildErr
			}
			ci, cfg.Direct = build, &selfupdate.Direct{Publisher: key.public, Package: build.Package}
			if status.Mode.onLAN {
				cfg.ServerSSH = onLAN(serverSSH, lanAddress)
			}
		}
		target, err = selfupdate.NewTarget(cfg)
	default:
		return deploy.Deployment{}, fmt.Errorf("%w %q (available: %s, %s)", ErrUnknownTarget, plan.Target, goflare.Worker, selfupdate.Server)
	}
	if err != nil {
		return deploy.Deployment{}, err
	}

	switch plan.CI {
	case gorelease.ThisComputer: // opened with the target, which sends what it builds
	case github.Actions:
		ci, err = github.New(github.Config{RootDir: rootDir, Runner: github.ExecRunner{}})
	case gorelease.Actions:
		ci, err = gorelease.NewCI(gorelease.CIConfig{RootDir: rootDir})
	default:
		return deploy.Deployment{}, fmt.Errorf("%w %q (available: %s, %s, %s)", ErrUnknownCI, plan.CI, github.Actions, gorelease.Actions, gorelease.ThisComputer)
	}
	if err != nil {
		return deploy.Deployment{}, err
	}

	makers, err := secretMakers(plan)
	if err != nil {
		return deploy.Deployment{}, err
	}

	d := deploy.Deployment{Plan: plan, Local: local, Makers: makers}
	d.Target, d.CI = target, ci
	return d, nil
}

// secretMakers builds one SecretMaker for each CreatedBy the plan names.
func secretMakers(plan deploy.Plan) ([]deploy.SecretMaker, error) {
	var makers []deploy.SecretMaker
	seen := make(map[deploy.MakerID]bool)
	for _, s := range plan.Secrets {
		if s.Source != deploy.Created || seen[s.CreatedBy] {
			continue
		}
		seen[s.CreatedBy] = true
		switch s.CreatedBy {
		case goflare.SiteToken:
			m, err := goflare.NewSiteTokenMaker(goflare.ZoneTokenConfig{Personal: keyringauto.OpenKeyring(keyring.PersonalService)})
			if err != nil {
				return nil, err
			}
			makers = append(makers, m)
		default:
			return nil, fmt.Errorf("%w %q (available: %s)", ErrUnknownSecretMaker, s.CreatedBy, goflare.SiteToken)
		}
	}
	return makers, nil
}

// repoOf is <owner/repo> of the project, "" without a github.com origin: Check asks for one.
func repoOf(rootDir string) string {
	repo, _ := gitmod.OriginRepo(rootDir)
	return repo
}

// keyOrEmpty is the value of key, "" when the keyring has none.
func keyOrEmpty(kr *keyring.Keyring, key string) (string, error) {
	v, err := kr.Get(key)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", nil
	}
	return v, err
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
		status, err := ReadMode(rootDir)
		if err != nil {
			return "", err
		}
		if log != nil {
			log(lineMode, status.Mode.Name)
		}
		return ToServer(d, log)
	}
}

// CheckServer is what gopush runs in a project before it publishes anything: when this computer is the one that sends
// the version (LocalNetwork, Tailscale), the server must be there and ready to take it. With GitHub building, the
// version waits there for the server, so nothing is asked.
// Example (cmd/gopush): goHandler.SetServerCheck(deployment.CheckServer(logger))
func CheckServer(log func(...any)) func(rootDir string) error {
	return func(rootDir string) error {
		status, err := ReadMode(rootDir)
		if errors.Is(err, deploy.ErrNoPlan) {
			return nil
		}
		if err != nil {
			return err
		}
		if !status.Mode.buildsHere() {
			return nil
		}
		d, err := Open(rootDir, log)
		if err != nil {
			return err
		}
		missing, err := d.Target.Check(d.Plan, nil)
		if err != nil {
			return err
		}
		if len(missing) > 0 {
			return fmt.Errorf("%w: %s %s: %s: %s; %s", ErrServerNotReady, lineMode, status.Mode.Name, missing[0].Item, missing[0].Why, lineHowToFix)
		}
		return nil
	}
}

// ToServer puts the tag at HEAD to work on the app's own server when the plan is self-hosted (Target
// selfupdate.Server): GitHub builds and signs the tag just pushed and the server downloads it (D46), or this computer
// builds it and sends it (LocalNetwork, Tailscale). It returns when the server runs it, so the
// line is true when a person reads it. Any other plan → "", nil.
// When all it lacks are automatic fixes (the release workflow file), it provisions them first. When something only a
// person can give is missing, the line names it: the code is already published, so that is not an error. A version
// that GitHub could not build or that the server took back is one.
// Example: line, err := deployment.ToServer(d, log) // "✅ Release v1.2.0 installed on the server"
func ToServer(d deploy.Deployment, log func(...any)) (string, error) {
	here := d.Plan.CI == gorelease.ThisComputer
	if d.Plan.Target != selfupdate.Server || !here && d.Plan.CI != gorelease.Actions {
		return "", nil
	}
	if log == nil {
		log = func(...any) {}
	}
	missing, err := d.Check()
	if err != nil {
		return "", err
	}
	if len(missing) > 0 && allAutomatic(missing) {
		if err := d.Provision(); err != nil {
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
	if !here { // a version built here is already built
		log(lineWaiting, run.ID, run.URL)
	}
	err = d.WaitUntilInstalled(run, nil)
	if errors.Is(err, selfupdate.ErrNoInstallRule) || errors.Is(err, selfupdate.ErrNoServerSSH) || errors.Is(err, selfupdate.ErrNoGitHubToken) {
		return fmt.Sprintf("%s %v; %s", lineNotInstalled, err, lineHowToFix), nil
	}
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNotOnServer, err)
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
