package devflow_test

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"webtyp.com/deploy"
	"webtyp.com/devflow/deployment"
	"webtyp.com/github"
	"webtyp.com/goflare"
	"webtyp.com/gorelease"
	"webtyp.com/selfupdate"
)

// modeProject is a project that declares where it runs, with dotEnv in its .env.
func modeProject(t *testing.T, target deploy.TargetID, ci deploy.CIID, dotEnv string) string {
	t.Helper()
	dir := t.TempDir()
	if err := deploy.Write(dir, deploy.Plan{Name: "shop", Domain: "app.example.com", Target: target, CI: ci}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(dotEnv), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func dotEnvOf(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDeployMode_IsFoundAndWrittenInDotEnv(t *testing.T) {
	for _, c := range []struct {
		target deploy.TargetID
		ci     deploy.CIID
		want   deployment.ModeID
	}{
		{selfupdate.Server, gorelease.Actions, deployment.GitHubTailscale},
		{goflare.Worker, github.Actions, deployment.GitHubCloudflare},
	} {
		dir := modeProject(t, c.target, c.ci, "# my notes\nPORT=8080\n")
		if _, err := deployment.ReadMode(dir); err != nil || strings.Contains(dotEnvOf(t, dir), deployment.EnvDeployMode) {
			t.Fatalf("reading the mode writes nothing: %v\n%s", err, dotEnvOf(t, dir))
		}
		status, err := deployment.DetectMode(dir)
		if err != nil || status.Mode.ID != c.want || !status.Automatic {
			t.Fatalf("got %+v, %v; want %s", status, err, c.want)
		}
		want := "# my notes\nPORT=8080\nDEPLOY_MODE=" + string(c.want) + "\nDEPLOY_MODE_AUTO=true\n"
		if got := dotEnvOf(t, dir); got != want {
			t.Fatalf(".env = %q, want %q", got, want)
		}
	}
}

func TestDeployMode_ChosenByHandStaysUntilAutomaticAgain(t *testing.T) {
	dir := modeProject(t, selfupdate.Server, gorelease.Actions, "")
	if s, err := deployment.ChooseMode(dir, deployment.GitHubTailscale); err != nil || s.Automatic {
		t.Fatalf("got %+v, %v", s, err)
	}
	if s, err := deployment.DetectMode(dir); err != nil || s.Automatic || s.Mode.ID != deployment.GitHubTailscale {
		t.Fatalf("starting again changed the person's choice: %+v, %v", s, err)
	}
	if s, err := deployment.ChooseMode(dir, ""); err != nil || !s.Automatic {
		t.Fatalf("got %+v, %v", s, err)
	}
	if got := dotEnvOf(t, dir); !strings.Contains(got, "DEPLOY_MODE_AUTO=true") {
		t.Fatalf(".env = %q", got)
	}
}

// With the server's local address known, the modes that build here can be chosen; none is taken by itself before the
// server is prepared for it, so publishing keeps working as before.
func TestDeployMode_TheOnesThatBuildHereAreChosenByHandUntilTheServerIsReady(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+t.TempDir()+"/none") // no keyring: this computer has no key yet
	dir := modeProject(t, selfupdate.Server, gorelease.Actions, "LAN_ADDRESS=203.0.113.9\n")
	s, err := deployment.DetectMode(dir)
	if err != nil || s.Mode.ID != deployment.GitHubTailscale {
		t.Fatalf("got %+v, %v", s, err)
	}
	var ids []string
	for _, m := range s.Available {
		ids = append(ids, string(m.ID))
	}
	if got := strings.Join(ids, " "); got != "local-network tailscale github-tailscale" {
		t.Fatalf("available: %s", got)
	}
	if s, err := deployment.ChooseMode(dir, deployment.LocalNetwork); err != nil || s.Mode.ID != deployment.LocalNetwork || s.Automatic {
		t.Fatalf("got %+v, %v", s, err)
	}
	if _, err := deployment.ChooseMode(modeProject(t, selfupdate.Server, gorelease.Actions, ""), deployment.LocalNetwork); !errors.Is(err, deployment.ErrUnknownMode) {
		t.Fatalf("without the server's local address there is no local network mode: %v", err)
	}
}

// Only a version that this computer has to send waits for the server; what GitHub builds is published as always.
func TestDeployMode_GopushAsksTheServerOnlyWhenItSendsTheVersion(t *testing.T) {
	check := deployment.CheckServer(func(...any) {})
	if err := check(t.TempDir()); err != nil {
		t.Fatalf("a library: %v", err)
	}
	if err := check(modeProject(t, selfupdate.Server, gorelease.Actions, "")); err != nil {
		t.Fatalf("GitHub builds: %v", err)
	}
}

// A mode the project cannot use is never carried out nor replaced in silence when a person wrote it.
func TestDeployMode_OneTheProjectCannotUse(t *testing.T) {
	wrong := "DEPLOY_MODE=github-cloudflare\n"
	dir := modeProject(t, selfupdate.Server, gorelease.Actions, wrong+"DEPLOY_MODE_AUTO=false\n")
	if _, err := deployment.DetectMode(dir); !errors.Is(err, deployment.ErrUnknownMode) || !strings.Contains(err.Error(), string(deployment.GitHubTailscale)) {
		t.Fatalf("the error must name what it can use, got %v", err)
	}
	if _, err := deployment.ChooseMode(dir, deployment.GitHubCloudflare); !errors.Is(err, deployment.ErrUnknownMode) {
		t.Fatalf("got %v", err)
	}
	if s, err := deployment.ChooseMode(dir, ""); err != nil || s.Mode.ID != deployment.GitHubTailscale {
		t.Fatalf("choosing another one repairs it: %+v, %v", s, err)
	}

	automatic := modeProject(t, selfupdate.Server, gorelease.Actions, wrong)
	if s, err := deployment.DetectMode(automatic); err != nil || s.Mode.ID != deployment.GitHubTailscale {
		t.Fatalf("an automatic one is found again: %+v, %v", s, err)
	}
	if _, err := deployment.DetectMode(t.TempDir()); !errors.Is(err, deploy.ErrNoPlan) {
		t.Fatalf("a project without config/deploy.go has no mode, got %v", err)
	}
}

func TestDeployMode_KnowsItIsInTheNetworkOfTheServer(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	own := ""
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil {
			own = n.IP.String()
		}
	}
	if own == "" {
		t.Skip("this computer has no network")
	}
	for address, want := range map[string]bool{own: true, "203.0.113.9": false, "127.0.0.1": false, "": false} {
		dir := modeProject(t, selfupdate.Server, gorelease.Actions, "LAN_ADDRESS="+address+"\n")
		if s, err := deployment.ReadMode(dir); err != nil || s.OnServerNetwork != want {
			t.Errorf("server at %q: got %v, %v; want %v", address, s.OnServerNetwork, err, want)
		}
	}
}
