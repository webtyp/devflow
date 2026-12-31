package devflow

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ParseCLIArgs parses command line arguments for devflow tools (gopush, gotest): the message, the tag, and whether
// help was requested.
func ParseCLIArgs(args []string) (message, tag string, isHelp bool) {
	if len(args) > 1 {
		switch strings.ToLower(args[1]) {
		case "help", "-help", "--help", "h", "-h", "?", "-?":
			return "", "", true
		}
		message = args[1]
	}
	if len(args) > 2 {
		tag = args[2]
	}
	return
}

// ErrGoPushArgs: gopush was given something it does not know. It publishes nothing: a mistyped option taken as the
// commit message would push the whole replace chain.
var ErrGoPushArgs = errors.New("gopush: nothing was published")

var versionTag = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// GoPushOptions are the parsed arguments of the gopush CLI.
type GoPushOptions struct {
	Message string
	Tag     string // "" = the next patch version
	IsHelp  bool

	SkipRace      bool
	NoCascade     bool
	KeepReplaces  bool
	CascadeOnly   bool
	WorkspaceWave bool
	CatchUp       bool
}

// ParseGoPushArgs parses `gopush 'message' [tag] [flags]`; flags may go anywhere.
// Example: opts, err := devflow.ParseGoPushArgs(os.Args[1:])
func ParseGoPushArgs(args []string) (GoPushOptions, error) {
	var opts GoPushOptions
	var positional []string
	for _, arg := range args {
		switch {
		case isHelpToken(arg):
			opts.IsHelp = true
		case arg == "--skip-race" || arg == "-R":
			opts.SkipRace = true
		case arg == "--no-cascade":
			opts.NoCascade = true
		case arg == "--keep-replaces":
			opts.KeepReplaces = true
		case arg == "--cascade-only":
			opts.CascadeOnly = true
		case arg == "--catch-up":
			opts.CatchUp = true
		case arg == "--workspace":
			opts.WorkspaceWave = true
		case strings.HasPrefix(arg, "-"):
			return GoPushOptions{}, fmt.Errorf("%w: unknown option %q", ErrGoPushArgs, arg)
		default:
			positional = append(positional, arg)
		}
	}
	if opts.CatchUp && len(positional) > 0 {
		return GoPushOptions{}, fmt.Errorf("%w: --catch-up publishes dependencies only and takes no message, got %q", ErrGoPushArgs, positional[0])
	}
	if len(positional) > 0 {
		opts.Message = positional[0]
	}
	if len(positional) > 1 {
		if opts.Tag = positional[1]; !versionTag.MatchString(opts.Tag) {
			return GoPushOptions{}, fmt.Errorf("%w: %q is not a version like v1.2.3 (is the message between quotes?)", ErrGoPushArgs, opts.Tag)
		}
	}
	if len(positional) > 2 {
		return GoPushOptions{}, fmt.Errorf("%w: unexpected %q", ErrGoPushArgs, positional[2])
	}
	return opts, nil
}

const (
	cmdDispatch = "dispatch"
	cmdPull     = "pull"
	cmdReply    = "reply"
	cmdApprove  = "approve"
	cmdClose    = "close"
)

// CodeJobCLIOpts holds parsed options for the codejob CLI.
type CodeJobCLIOpts struct {
	Command        string // cmdDispatch, cmdPull, cmdReply, cmdApprove, cmdClose, or ""
	Message        string // only filled for close
	Tag            string // only filled for close
	ReplyText      string // only filled for reply
	ParseError     string // set if parsing fails
	IsHelp         bool
	IsResetGHToken bool
	CIPhase        string // "dispatch", "review", "verdict", "publish"
	InitAction     bool
	Force          bool
	Org            string
	Visibility     string
}

// ParseCodeJobFlags parses the complete set of flags and positional arguments for the codejob CLI.
func ParseCodeJobFlags(args []string) CodeJobCLIOpts {
	var opts CodeJobCLIOpts
	var remaining []string

	if len(args) == 0 {
		return opts
	}

	for i := 1; i < len(args); i++ {
		arg := args[i]
		if arg == "-h" || arg == "--help" || arg == "help" {
			opts.IsHelp = true
		} else if arg == "--reset-gh-token" {
			opts.IsResetGHToken = true
		} else if arg == "--init-action" {
			opts.InitAction = true
		} else if arg == "--force" {
			opts.Force = true
		} else if strings.HasPrefix(arg, "--ci=") {
			opts.CIPhase = strings.TrimPrefix(arg, "--ci=")
		} else if arg == "--ci" && i+1 < len(args) {
			opts.CIPhase = args[i+1]
			i++
		} else if strings.HasPrefix(arg, "--org=") {
			opts.Org = strings.TrimPrefix(arg, "--org=")
		} else if arg == "--org" && i+1 < len(args) {
			opts.Org = args[i+1]
			i++
		} else if strings.HasPrefix(arg, "--visibility=") {
			opts.Visibility = strings.TrimPrefix(arg, "--visibility=")
		} else if arg == "--visibility" && i+1 < len(args) {
			opts.Visibility = args[i+1]
			i++
		} else if strings.HasPrefix(arg, "-") {
			opts.ParseError = "codejob: unknown option \"" + arg + "\"; run codejob for help"
			return opts
		} else {
			remaining = append(remaining, arg)
		}
	}

	// Flags like --ci, --init-action or --help do not require a command; remaining args are
	// processed anyway because some callers pass --ci alongside a message.
	if len(remaining) > 0 {
		cmd := remaining[0]
		switch cmd {
		case cmdDispatch, cmdPull, cmdApprove:
			opts.Command = cmd
			if len(remaining) > 1 {
				opts.ParseError = "codejob: unknown command \"" + strings.Join(remaining[1:], " ") + "\"; run codejob for help"
			}
		case cmdReply:
			opts.Command = cmd
			if len(remaining) > 1 {
				opts.ReplyText = remaining[1]
				if len(remaining) > 2 {
					opts.ParseError = "codejob: unknown command \"" + strings.Join(remaining[2:], " ") + "\"; run codejob for help"
				}
			} else {
				opts.ParseError = "codejob: reply needs a message: codejob reply \"text\""
			}
		case cmdClose:
			opts.Command = cmd
			if len(remaining) > 1 {
				opts.Message = remaining[1]
				if len(remaining) > 2 {
					opts.Tag = remaining[2]
				}
				if len(remaining) > 3 {
					opts.ParseError = "codejob: unknown command \"" + strings.Join(remaining[3:], " ") + "\"; run codejob for help"
				}
			} else {
				opts.ParseError = "codejob: close needs a commit message: codejob close \"message\" [tag]"
			}
		default:
			opts.ParseError = "codejob: unknown command \"" + cmd + "\"; run codejob for help"
		}
	}

	return opts
}
