package devflow_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"webtyp.com/deploy"
	"webtyp.com/devflow/deployment"
	"webtyp.com/goflare"
	"webtyp.com/gorelease"
	"webtyp.com/lang"
	"webtyp.com/selfupdate"
)

// fakeTarget and fakeCI stand at the edge of deploy.Deployment: the real Deployment.Release runs over them.
type fakeTarget struct {
	id      deploy.TargetID
	missing []deploy.Missing
	install error // what InstallVersion answers
}

func (f fakeTarget) ID() deploy.TargetID        { return f.id }
func (f fakeTarget) Job(deploy.Plan) deploy.Job { return deploy.Job{} }
func (f fakeTarget) Check(deploy.Plan, deploy.Destination) ([]deploy.Missing, error) {
	return f.missing, nil
}
func (f fakeTarget) Provision(deploy.Plan, deploy.Destination) error { return nil }
func (f fakeTarget) Rotate(deploy.Plan, deploy.Destination) error    { return nil }
func (f fakeTarget) Runtime(deploy.Plan) deploy.Destination          { return nil }

func (f fakeTarget) InstallVersion(deploy.Plan, string) error { return f.install }

type fakeCI struct {
	id         deploy.CIID
	released   *int
	permission *bool // nil or true: the CI's automatic fix (its release workflow) is in place
}

func (f fakeCI) ID() deploy.CIID { return f.id }
func (f fakeCI) Check(deploy.Plan, deploy.Job) ([]deploy.Missing, error) {
	if f.permission != nil && !*f.permission {
		return []deploy.Missing{{Item: lang.Text("Release workflow"), Fix: deploy.FixAutomatic}}, nil
	}
	return nil, nil
}
func (f fakeCI) Provision(deploy.Plan, deploy.Job) error {
	if f.permission != nil {
		*f.permission = true
	}
	return nil
}
func (f fakeCI) Secrets(deploy.Plan) deploy.Destination { return nil }
func (f fakeCI) Release(deploy.Plan) (deploy.Run, error) {
	*f.released++
	return deploy.Run{ID: "v1.2.0"}, nil
}
func (f fakeCI) Status(deploy.Run) (deploy.RunState, error) { return deploy.RunSucceeded, nil }

type noKeys struct{}

func (noKeys) Has(string) (bool, error) { return false, nil }
func (noKeys) Put(string, string) error { return nil }

func selfHosted(missing []deploy.Missing, released *int) deploy.Deployment {
	plan := deploy.Plan{Name: "shop", Domain: "app.example.com", Target: selfupdate.Server, CI: gorelease.Actions}
	d := deploy.Deployment{Plan: plan, Local: noKeys{}}
	d.Target = fakeTarget{id: selfupdate.Server, missing: missing}
	d.CI = fakeCI{id: gorelease.Actions, released: released}
	return d
}

func TestServerRelease_ReadyReleasesTheTag(t *testing.T) {
	released := 0
	line, err := deployment.ToServer(selfHosted(nil, &released), nil)
	if err != nil {
		t.Fatal(err)
	}
	if released != 1 || line != "✅ Release v1.2.0 installed on the server" {
		t.Fatalf("released %d times, line %q", released, line)
	}
}

func TestServerRelease_MissingIsListedNotReleased(t *testing.T) {
	released := 0
	missing := []deploy.Missing{{Item: lang.Text("Server installation"), Fix: deploy.FixManual}}
	line, err := deployment.ToServer(selfHosted(missing, &released), nil)
	if err != nil {
		t.Fatalf("a deployment not ready is not an error (the code is already published): %v", err)
	}
	if released != 0 || !strings.Contains(line, "Server installation") {
		t.Fatalf("released %d times, line %q", released, line)
	}
}

func TestServerRelease_OtherPlansAreLeftAlone(t *testing.T) {
	released := 0
	d := selfHosted(nil, &released)
	d.Plan.Target, d.Plan.CI = goflare.Worker, gorelease.Actions
	if line, err := deployment.ToServer(d, nil); err != nil || line != "" || released != 0 {
		t.Fatalf("line %q, err %v, released %d", line, err, released)
	}
}

func TestServerRelease_PushRunsItAfterTheTag(t *testing.T) {
	mockGit := &MockGitClient{log: func(args ...any) {}}
	dir, cleanup := testCreateGoModule("github.com/test/repo")
	defer cleanup()
	defer testChdir(t, dir)()

	goHandler := newGoHandlerWithMockBackup(t, mockGit)
	var gotDir string
	goHandler.SetServerRelease(func(rootDir string) (string, error) {
		gotDir = rootDir
		return "✅ Release v0.0.1 installed on the server", nil
	})
	result, err := goHandler.Push("test update", "v0.0.1", true, true, true, true, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if gotDir == "" || !strings.Contains(result.Summary, "✅ Release v0.0.1 installed on the server") {
		t.Fatalf("server release not run (dir %q), summary: %s", gotDir, result.Summary)
	}

	goHandler.SetServerRelease(func(string) (string, error) { return "", errors.New("docker push denied") })
	if _, err := goHandler.Push("test update", "v0.0.2", true, true, true, true, false, false, ""); err == nil || !strings.Contains(err.Error(), "docker push denied") {
		t.Fatalf("a failed release must fail gopush, got %v", err)
	}
}

// A server that cannot take the version stops gopush before the tag: nothing is published. This computer is the one
// that builds it there, so gopush says so and releases it as any other.
func TestServerRelease_AServerThatIsNotReadyStopsBeforeTheTag(t *testing.T) {
	dir, cleanup := testCreateGoModule("github.com/test/repo")
	defer cleanup()
	defer testChdir(t, dir)()
	goHandler := newGoHandlerWithMockBackup(t, &MockGitClient{log: func(...any) {}})
	released := 0
	goHandler.SetServerRelease(func(string) (string, error) { released++; return "", nil })
	goHandler.SetServerCheck(func(string) error { return deployment.ErrServerNotReady })
	result, err := goHandler.Push("test update", "v0.0.1", true, true, true, true, false, false, "")
	if !errors.Is(err, deployment.ErrServerNotReady) || result.Tag != "" || released != 0 {
		t.Fatalf("tag %q, released %d, err %v", result.Tag, released, err)
	}

	d := selfHosted(nil, &released)
	d.Plan.CI, d.CI = gorelease.ThisComputer, fakeCI{id: gorelease.ThisComputer, released: &released}
	var said strings.Builder
	line, err := deployment.ToServer(d, func(a ...any) { fmt.Fprintln(&said, a...) })
	if err != nil || line != "✅ Release v1.2.0 installed on the server" || released != 1 || strings.Contains(said.String(), "GitHub") {
		t.Fatalf("line %q, released %d, err %v, said %s", line, released, err, said.String())
	}
}

// D38: when all that is missing is automatic (the GitHub permission, which asks the person for one click in the
// browser), gopush provisions it and releases, instead of telling the person to run something.
func TestServerRelease_AutomaticMissingIsProvisionedThenReleased(t *testing.T) {
	released, permission := 0, false
	d := selfHosted(nil, &released)
	d.CI = fakeCI{id: gorelease.Actions, released: &released, permission: &permission}
	line, err := deployment.ToServer(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !permission || released != 1 || line != "✅ Release v1.2.0 installed on the server" {
		t.Fatalf("permission %v, released %d, line %q", permission, released, line)
	}
}

// D39: when the server install needs something only a person gives (the first-time sudo rule here), gopush does not
// fail — the code is published — and the line carries the one command to run.
func TestServerRelease_InstallThatNeedsAPersonIsListedNotFailed(t *testing.T) {
	released := 0
	d := selfHosted(nil, &released)
	firstTime := fmt.Errorf("%w: run once in a terminal: ssh -t deploy@203.0.113.7 sudo /usr/local/bin/selfupdate install acme/shop", selfupdate.ErrNoInstallRule)
	d.Target = fakeTarget{id: selfupdate.Server, install: firstTime}
	line, err := deployment.ToServer(d, nil)
	if err != nil {
		t.Fatalf("gopush must not fail on a step only a person can do: %v", err)
	}
	if !strings.HasPrefix(line, "⚠️ published but not installed on the server:") || !strings.Contains(line, "ssh -t deploy@203.0.113.7 sudo") {
		t.Fatalf("line %q", line)
	}
}

// D46: gopush never says a version is on the server when the server took it back.
func TestServerRelease_VersionTheServerTookBackFailsGopush(t *testing.T) {
	released := 0
	d := selfHosted(nil, &released)
	d.Target = fakeTarget{id: selfupdate.Server, install: fmt.Errorf("%w v1.2.0: %v", selfupdate.ErrNotInstalled, selfupdate.ErrUnhealthy)}
	line, err := deployment.ToServer(d, nil)
	if line != "" || !errors.Is(err, deployment.ErrNotOnServer) || !strings.Contains(err.Error(), "did not become healthy") {
		t.Fatalf("line %q, err %v; want ErrNotOnServer with the server's reason", line, err)
	}
}
