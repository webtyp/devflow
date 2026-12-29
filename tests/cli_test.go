package devflow_test

import (
	"errors"
	"testing"

	"webtyp.com/devflow"
)

func TestParseCLIArgs(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantMsg    string
		wantTag    string
		wantIsHelp bool
	}{
		{
			name:       "Help - help",
			args:       []string{"cmd", "help"},
			wantIsHelp: true,
		},
		{
			name:       "Help - -help",
			args:       []string{"cmd", "-help"},
			wantIsHelp: true,
		},
		{
			name:       "Help - --help",
			args:       []string{"cmd", "--help"},
			wantIsHelp: true,
		},
		{
			name:       "Help - h",
			args:       []string{"cmd", "h"},
			wantIsHelp: true,
		},
		{
			name:       "Help - -h",
			args:       []string{"cmd", "-h"},
			wantIsHelp: true,
		},
		{
			name:       "Help - ?",
			args:       []string{"cmd", "?"},
			wantIsHelp: true,
		},
		{
			name:       "Help - -?",
			args:       []string{"cmd", "-?"},
			wantIsHelp: true,
		},
		{
			name:       "Message only",
			args:       []string{"cmd", "feat: something"},
			wantMsg:    "feat: something",
			wantTag:    "",
			wantIsHelp: false,
		},
		{
			name:       "Message and tag",
			args:       []string{"cmd", "feat: something", "v1.2.3"},
			wantMsg:    "feat: something",
			wantTag:    "v1.2.3",
			wantIsHelp: false,
		},
		{
			name:       "Empty args",
			args:       []string{"cmd"},
			wantMsg:    "",
			wantTag:    "",
			wantIsHelp: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg, tag, isHelp := devflow.ParseCLIArgs(tt.args)
			if msg != tt.wantMsg {
				t.Errorf("ParseCLIArgs() msg = %v, want %v", msg, tt.wantMsg)
			}
			if tag != tt.wantTag {
				t.Errorf("ParseCLIArgs() tag = %v, want %v", tag, tt.wantTag)
			}
			if isHelp != tt.wantIsHelp {
				t.Errorf("ParseCLIArgs() isHelp = %v, want %v", isHelp, tt.wantIsHelp)
			}
		})
	}
}

func TestParseGoPushArgs(t *testing.T) {
	opts, err := devflow.ParseGoPushArgs([]string{"--no-cascade", "feat: test", "v0.3.0", "-R"})
	want := devflow.GoPushOptions{Message: "feat: test", Tag: "v0.3.0", NoCascade: true, SkipRace: true}
	if err != nil || opts != want {
		t.Fatalf("got %+v, %v; want %+v", opts, err, want)
	}
	if opts, err = devflow.ParseGoPushArgs([]string{"--help"}); err != nil || !opts.IsHelp {
		t.Fatalf("--help: %+v, %v", opts, err)
	}
}

// Regression: `gopush --version` took the option as the commit message and published the whole replace chain.
func TestParseGoPushArgs_RefusesWhatItDoesNotKnow(t *testing.T) {
	for _, args := range [][]string{
		{"--version"},
		{"feat: test", "--no-cascde"},
		{"fix:", "bug"}, // a message without quotes
		{"feat: test", "v0.3.0", "extra"},
	} {
		if opts, err := devflow.ParseGoPushArgs(args); !errors.Is(err, devflow.ErrGoPushArgs) {
			t.Errorf("%q was accepted: %+v, %v", args, opts, err)
		}
	}
	if opts := devflow.ParseCodeJobFlags([]string{"codejob", "close", "--version"}); opts.ParseError == "" {
		t.Errorf("codejob close --version was accepted: %+v", opts)
	}
}

func TestParseArgs_CIPhases(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		wantCIPhase string
		wantCmd     string
	}{
		{
			name:        "--ci dispatch as separate arg",
			args:        []string{"cmd", "--ci", "dispatch"},
			wantCIPhase: "dispatch",
		},
		{
			name:        "--ci review as separate arg",
			args:        []string{"cmd", "--ci", "review"},
			wantCIPhase: "review",
		},
		{
			name:        "--ci verdict as separate arg",
			args:        []string{"cmd", "--ci", "verdict"},
			wantCIPhase: "verdict",
		},
		{
			name:        "--ci publish as separate arg",
			args:        []string{"cmd", "--ci", "publish"},
			wantCIPhase: "publish",
		},
		{
			name:        "--ci=<phase> inline form",
			args:        []string{"cmd", "--ci=dispatch"},
			wantCIPhase: "dispatch",
		},
		{
			name:    "no --ci flag leaves CIPhase empty",
			args:    []string{"cmd", "dispatch"},
			wantCmd: "dispatch",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := devflow.ParseCodeJobFlags(tt.args)
			if opts.CIPhase != tt.wantCIPhase {
				t.Errorf("ParseCodeJobFlags() CIPhase = %q, want %q", opts.CIPhase, tt.wantCIPhase)
			}
			if opts.Command != tt.wantCmd {
				t.Errorf("ParseCodeJobFlags() Command = %q, want %q", opts.Command, tt.wantCmd)
			}
		})
	}
}

func TestParseArgs_InitFlags(t *testing.T) {
	tests := []struct {
		name           string
		args           []string
		wantInitAction bool
		wantForce      bool
		wantOrg        string
		wantVisibility string
	}{
		{
			name:           "--init-action alone",
			args:           []string{"cmd", "--init-action"},
			wantInitAction: true,
		},
		{
			name:           "--init-action --force",
			args:           []string{"cmd", "--init-action", "--force"},
			wantInitAction: true,
			wantForce:      true,
		},
		{
			name:           "--init-action --org as separate arg",
			args:           []string{"cmd", "--init-action", "--org", "myorg"},
			wantInitAction: true,
			wantOrg:        "myorg",
		},
		{
			name:           "--init-action --org=<name> inline form",
			args:           []string{"cmd", "--init-action", "--org=myorg"},
			wantInitAction: true,
			wantOrg:        "myorg",
		},
		{
			name:           "--visibility as separate arg",
			args:           []string{"cmd", "--init-action", "--org", "myorg", "--visibility", "private"},
			wantInitAction: true,
			wantOrg:        "myorg",
			wantVisibility: "private",
		},
		{
			name:           "--visibility=<v> inline form",
			args:           []string{"cmd", "--init-action", "--visibility=all"},
			wantInitAction: true,
			wantVisibility: "all",
		},
		{
			name: "no init flags",
			args: []string{"cmd", "dispatch"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := devflow.ParseCodeJobFlags(tt.args)
			if opts.InitAction != tt.wantInitAction {
				t.Errorf("ParseCodeJobFlags() InitAction = %v, want %v", opts.InitAction, tt.wantInitAction)
			}
			if opts.Force != tt.wantForce {
				t.Errorf("ParseCodeJobFlags() Force = %v, want %v", opts.Force, tt.wantForce)
			}
			if opts.Org != tt.wantOrg {
				t.Errorf("ParseCodeJobFlags() Org = %q, want %q", opts.Org, tt.wantOrg)
			}
			if opts.Visibility != tt.wantVisibility {
				t.Errorf("ParseCodeJobFlags() Visibility = %q, want %q", opts.Visibility, tt.wantVisibility)
			}
		})
	}
}

func TestParseCodeJobFlags_ExplicitCommands(t *testing.T) {
	tests := []struct {
		name          string
		args          []string
		wantCommand   string
		wantMessage   string
		wantTag       string
		wantReplyText string
		wantError     string
	}{
		{
			name:        "Bare dispatch",
			args:        []string{"codejob", "dispatch"},
			wantCommand: "dispatch",
		},
		{
			name:        "Dispatch with extra arg",
			args:        []string{"codejob", "dispatch", "foo"},
			wantCommand: "dispatch",
			wantError:   "codejob: unknown command \"foo\"; run codejob for help",
		},
		{
			name:        "Bare pull",
			args:        []string{"codejob", "pull"},
			wantCommand: "pull",
		},
		{
			name:        "Bare reply (error)",
			args:        []string{"codejob", "reply"},
			wantCommand: "reply",
			wantError:   "codejob: reply needs a message: codejob reply \"text\"",
		},
		{
			name:          "Reply with text",
			args:          []string{"codejob", "reply", "some message"},
			wantCommand:   "reply",
			wantReplyText: "some message",
		},
		{
			name:          "Reply with text and extra arg",
			args:          []string{"codejob", "reply", "some message", "foo"},
			wantCommand:   "reply",
			wantReplyText: "some message",
			wantError:     "codejob: unknown command \"foo\"; run codejob for help",
		},
		{
			name:        "Bare approve",
			args:        []string{"codejob", "approve"},
			wantCommand: "approve",
		},
		{
			name:        "Bare close (error)",
			args:        []string{"codejob", "close"},
			wantCommand: "close",
			wantError:   "codejob: close needs a commit message: codejob close \"message\" [tag]",
		},
		{
			name:        "Close with message",
			args:        []string{"codejob", "close", "chore: xyz"},
			wantCommand: "close",
			wantMessage: "chore: xyz",
		},
		{
			name:        "Close with message and tag",
			args:        []string{"codejob", "close", "chore: xyz", "v1.0.0"},
			wantCommand: "close",
			wantMessage: "chore: xyz",
			wantTag:     "v1.0.0",
		},
		{
			name:        "Close with message, tag, and extra arg",
			args:        []string{"codejob", "close", "chore: xyz", "v1.0.0", "foo"},
			wantCommand: "close",
			wantMessage: "chore: xyz",
			wantTag:     "v1.0.0",
			wantError:   "codejob: unknown command \"foo\"; run codejob for help",
		},
		{
			name:      "Unknown command",
			args:      []string{"codejob", "unknowncmd"},
			wantError: "codejob: unknown command \"unknowncmd\"; run codejob for help",
		},
		{
			name:      "Positional message no longer works",
			args:      []string{"codejob", "fix: everything"},
			wantError: "codejob: unknown command \"fix: everything\"; run codejob for help",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := devflow.ParseCodeJobFlags(tt.args)
			if opts.Command != tt.wantCommand {
				t.Errorf("expected Command %q, got %q", tt.wantCommand, opts.Command)
			}
			if opts.Message != tt.wantMessage {
				t.Errorf("expected Message %q, got %q", tt.wantMessage, opts.Message)
			}
			if opts.Tag != tt.wantTag {
				t.Errorf("expected Tag %q, got %q", tt.wantTag, opts.Tag)
			}
			if opts.ReplyText != tt.wantReplyText {
				t.Errorf("expected ReplyText %q, got %q", tt.wantReplyText, opts.ReplyText)
			}
			if opts.ParseError != tt.wantError {
				t.Errorf("expected ParseError %q, got %q", tt.wantError, opts.ParseError)
			}
		})
	}
}
