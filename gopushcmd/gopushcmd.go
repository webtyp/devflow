// Package gopushcmd is the gopush command as a function, for the programs that carry it inside.
package gopushcmd

import (
	"context"
	"fmt"
	"os"
	"strings"

	"webtyp.com/devflow"
	"webtyp.com/devflow/deployment"
	gitmod "webtyp.com/git"
	keyring "webtyp.com/keyring/auto"
)

// Run is the whole gopush command in the current folder: args are its arguments without the program name, and it returns
// the exit code. cmd/gopush is this and nothing else, and `webtyp gopush` runs the same, so a person who publishes from
// the DEPLOY tab of webtyp needs no other program.
// Example: os.Exit(gopushcmd.Run(args))
func Run(args []string) int {
	usage := func() {
		fmt.Fprintf(os.Stderr, `gopush - Complete Go project workflow: auto-publish local replace chain + test + git push + consolidated cascade

Usage:
    gopush 'commit message' [tag]

Arguments:
    message    Commit message (required; reused for unpublished local replace dependencies)
    tag        Tag name for the current module (optional, auto-generated if not provided)

Examples:
    gopush 'feat: new feature'
    gopush 'fix: bug' 'v1.2.3'
    gopush --workspace 'feat: publish whole workspace wave'

Flags:
    --workspace       Publish all unpublished repos in the workspace in parallel topological levels + 1 cascade
    --no-cascade      Publish this module (and its replace chain) only; skip dependent cascade
    --cascade-only    Publish nothing; update dependents to the version already tagged at HEAD
                      (recovers a cascade that did not run). No message needed.
    --catch-up        Move every clean module of the workspace to the latest version of everything it
                      requires, each one tested and published once, in dependency order. No message.
    --keep-replaces   Skip auto-publishing unpublished local replaces and tag with them in place

`)
	}

	opts, err := devflow.ParseGoPushArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	// Message is mandatory to publish, unless in an active codejob session
	if opts.IsHelp || (!opts.CascadeOnly && !opts.CatchUp && opts.Message == "" && !devflow.IsEnvironmentValid(".env")) {
		usage()
		return 0
	}

	say := func(a ...any) { fmt.Println(a...) }
	dir, _ := os.Getwd()
	release, err := devflow.WaitForPublishTurn(context.Background(), dir+": gopush "+strings.Join(args, " "), say)
	if err != nil {
		fmt.Println("Push failed:", err)
		return 1
	}
	defer release()
	devflow.RestoreOnInterrupt(say)

	git, err := gitmod.NewGit()
	if err != nil {
		fmt.Println("Error:", err)
		return 1
	}

	auth := gitmod.NewGitHubOAuth()
	kr, err := keyring.NewKeyring("devflow")
	if err != nil {
		fmt.Println("Error:", err)
		return 1
	}
	auth.SetStore(kr)
	git.SetAuthRetrier(auth)

	goHandler, err := devflow.NewGo(git)
	if err != nil {
		fmt.Println("Error:", err)
		return 1
	}
	goHandler.SetSumDBClient(&gitmod.HTTPSumDB{})
	goHandler.SetKeepReplaces(opts.KeepReplaces)
	goHandler.SetWorkspaceWave(opts.WorkspaceWave)
	goHandler.SetServerCheck(deployment.CheckServer(say))
	goHandler.SetServerRelease(deployment.ReleaseToServer(say))

	if opts.CatchUp {
		if err := goHandler.CatchUp(""); err != nil {
			fmt.Println("Catch-up failed:", err)
			return 1
		}
		return 0
	}

	if opts.CascadeOnly {
		summary, err := goHandler.CascadeHead("")
		if err != nil {
			fmt.Println("Cascade failed:", err)
			return 1
		}
		fmt.Println(summary.Summary)
		return 0
	}

	// Run Push with parsed options
	summary, err := goHandler.Push(opts.Message, opts.Tag, false, opts.SkipRace, opts.NoCascade, false, false, false, "")
	if err != nil {
		fmt.Println("Push failed:", err)
		return 1
	}

	fmt.Println(summary.Summary)
	return 0
}
