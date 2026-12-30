package deployment

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"webtyp.com/deploy"
	"webtyp.com/env"
	"webtyp.com/github"
	"webtyp.com/goflare"
	"webtyp.com/gorelease"
	"webtyp.com/lang"
	"webtyp.com/selfupdate"
)

// ModeID names one way to put a version to work: who builds it and how it reaches where it runs. It is the value of
// EnvDeployMode, so it never changes once published.
type ModeID string

const (
	// LocalNetwork: this computer builds and sends the version to the app's own server through the network both are in.
	LocalNetwork ModeID = "local-network"
	// Tailscale: the same, through Tailscale, from anywhere.
	Tailscale ModeID = "tailscale"
	// GitHubTailscale: GitHub Actions builds and signs; the order to install goes to the app's own server over Tailscale.
	GitHubTailscale ModeID = "github-tailscale"
	// GitHubCloudflare: GitHub Actions builds and publishes a Worker to Cloudflare.
	GitHubCloudflare ModeID = "github-cloudflare"
)

const (
	// EnvDeployMode is the project's .env key with the mode in use. DetectMode writes it; nobody has to.
	EnvDeployMode = "DEPLOY_MODE"
	// EnvDeployModeAuto is "false" when a person chose the mode by hand: DetectMode then leaves it alone.
	EnvDeployModeAuto = "DEPLOY_MODE_AUTO"
)

var (
	// ErrUnknownMode: EnvDeployMode names a mode that does not exist, or that this project cannot use.
	ErrUnknownMode = errors.New("the deployment mode is not one this project can use")
	// ErrNoMode: no mode has the Target of config/deploy.go.
	ErrNoMode = errors.New("no deployment mode has the Target of config/deploy.go")
)

// Mode is one entry of the closed list of modes. Its requirements are what Deployment.Check of its Target and CI ask.
type Mode struct {
	ID   ModeID
	Name lang.Text // what a person reads, e.g. "GitHub + Tailscale"

	target deploy.TargetID
	ci     deploy.CIID // who builds: the mode decides it
	// onLAN: the server is reached at selfupdate.EnvLANAddress, without Tailscale nor internet.
	onLAN bool
}

// buildsHere reports whether this computer builds the version and sends it to the server.
func (m Mode) buildsHere() bool { return m.ci == gorelease.ThisComputer }

// modes is the closed list, the fastest first: DetectMode takes the first one that works here without asking a person
// for anything. A new mode is one more entry here, never a branch in the others.
var modes = []Mode{
	{ID: LocalNetwork, Name: "Local network", target: selfupdate.Server, ci: gorelease.ThisComputer, onLAN: true},
	{ID: Tailscale, Name: "Tailscale", target: selfupdate.Server, ci: gorelease.ThisComputer},
	{ID: GitHubTailscale, Name: "GitHub + Tailscale", target: selfupdate.Server, ci: gorelease.Actions},
	{ID: GitHubCloudflare, Name: "GitHub + Cloudflare", target: goflare.Worker, ci: github.Actions},
}

// ModeStatus is the mode a project deploys with and why.
type ModeStatus struct {
	Mode      Mode
	Automatic bool   // webtyp chose it; false = a person did
	Available []Mode // the ones this project can use, to choose from
	// OnServerNetwork: this computer is in the local network of the server (selfupdate.EnvLANAddress).
	OnServerNetwork bool
}

// DetectMode finds the mode for this project and this computer and writes it in the project's .env. webtyp runs it once,
// when it starts. A mode chosen by hand (ChooseMode) stays. No config/deploy.go → deploy.ErrNoPlan.
// Example: status, err := deployment.DetectMode(".") // status.Mode.Name == "GitHub + Tailscale"
func DetectMode(rootDir string) (ModeStatus, error) {
	status, err := ReadMode(rootDir)
	foundAgain := status.Automatic && errors.Is(err, ErrUnknownMode) // nobody chose it: it is simply found again
	if err != nil && !foundAgain {
		return status, err
	}
	if !status.Automatic {
		return status, nil
	}
	status.Mode = status.automatic(rootDir)
	return status, writeMode(rootDir, status)
}

// automatic is the first mode that works as things are. One that builds here needs the server at hand and already
// prepared for this computer: until a person prepares it, the versions keep coming from GitHub.
func (s ModeStatus) automatic(rootDir string) Mode {
	for _, m := range s.Available {
		if !m.buildsHere() || (!m.onLAN || s.OnServerNetwork) && serverTakesFrom(rootDir, m) {
			return m
		}
	}
	return s.byDefault()
}

// byDefault is the mode of a project nobody looked at yet: the one that asks nothing of this computer.
func (s ModeStatus) byDefault() Mode {
	for _, m := range s.Available {
		if !m.buildsHere() {
			return m
		}
	}
	return s.Available[0]
}

// ReadMode is the mode in use as the project's .env says, without changing it (gopush). Without one there, it is the
// GitHub one.
// Example: status, err := deployment.ReadMode(".")
func ReadMode(rootDir string) (ModeStatus, error) {
	if _, err := os.Stat(filepath.Join(rootDir, deploy.DefaultFile)); err != nil {
		return ModeStatus{}, deploy.ErrNoPlan
	}
	plan, err := deploy.Scan(rootDir)
	if err != nil {
		return ModeStatus{}, err
	}
	dotEnv := filepath.Join(rootDir, selfupdate.FileEnv)
	lanAddress, _ := env.LookupAt(selfupdate.EnvLANAddress, dotEnv)
	auto, _ := env.LookupAt(EnvDeployModeAuto, dotEnv)
	status := ModeStatus{Automatic: auto != strconv.FormatBool(false), OnServerNetwork: onNetworkOf(lanAddress)}
	for _, m := range modes {
		if m.target == plan.Target && (!m.onLAN || lanAddress != "") {
			status.Available = append(status.Available, m)
		}
	}
	if len(status.Available) == 0 {
		return status, fmt.Errorf("%w: %s", ErrNoMode, plan.Target)
	}
	id, _ := env.LookupAt(EnvDeployMode, dotEnv)
	if id == "" {
		status.Mode = status.byDefault()
		return status, nil
	}
	status.Mode, err = status.find(ModeID(id))
	return status, err
}

// ChooseMode sets the mode by hand; the next starts keep it. "" goes back to the automatic one.
// Example: status, err := deployment.ChooseMode(".", deployment.GitHubTailscale)
func ChooseMode(rootDir string, id ModeID) (ModeStatus, error) {
	status, err := ReadMode(rootDir)
	if err != nil && !errors.Is(err, ErrUnknownMode) { // choosing is how a wrong one is fixed
		return status, err
	}
	status.Automatic = id == ""
	if status.Automatic {
		status.Mode = status.automatic(rootDir)
	} else if status.Mode, err = status.find(id); err != nil {
		return status, err
	}
	return status, writeMode(rootDir, status)
}

func (s ModeStatus) find(id ModeID) (Mode, error) {
	var names []string
	for _, m := range s.Available {
		if m.ID == id {
			return m, nil
		}
		names = append(names, string(m.ID))
	}
	return Mode{}, fmt.Errorf("%w: %s=%s (it can use: %s)", ErrUnknownMode, EnvDeployMode, id, strings.Join(names, ", "))
}

// writeMode writes only what changed: the person has the .env open in the editor.
func writeMode(rootDir string, s ModeStatus) error {
	dotEnv := filepath.Join(rootDir, selfupdate.FileEnv)
	for _, kv := range [][2]string{
		{EnvDeployMode, string(s.Mode.ID)},
		{EnvDeployModeAuto, strconv.FormatBool(s.Automatic)},
	} {
		if now, ok := env.LookupAt(kv[0], dotEnv); ok && now == kv[1] {
			continue
		}
		if err := env.WriteAt(kv[0], kv[1], dotEnv); err != nil {
			return err
		}
	}
	return nil
}

// onNetworkOf reports whether address is in a network this computer has a cable or WiFi in: same network and mask.
func onNetworkOf(address string) bool {
	ip := net.ParseIP(strings.TrimSpace(address))
	if ip == nil || ip.IsLoopback() {
		return false
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.Contains(ip) {
			return true
		}
	}
	return false
}
