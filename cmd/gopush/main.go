package main

import (
	"fmt"
	gitmod "webtyp.com/git"
	"os"

	"webtyp.com/devflow"
	"webtyp.com/devflow/deployment"
	keyring "webtyp.com/keyring/auto"
)

func main() {
	devflow.MaybeRunStyleTool()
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
    --keep-replaces   Skip auto-publishing unpublished local replaces and tag with them in place

`)
	}

	opts, err := devflow.ParseGoPushArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	// Message is mandatory to publish, unless in an active codejob session
	if opts.IsHelp || (!opts.CascadeOnly && opts.Message == "" && !devflow.IsEnvironmentValid(".env")) {
		usage()
		os.Exit(0)
	}

	git, err := gitmod.NewGit()
	if err != nil {
		fmt.Println("Error:", err)
		os.Exit(1)
	}

	auth := gitmod.NewGitHubOAuth()
	kr, err := keyring.NewKeyring("devflow")
	if err != nil {
		fmt.Println("Error:", err)
		os.Exit(1)
	}
	auth.SetStore(kr)
	git.SetAuthRetrier(auth)

	goHandler, err := devflow.NewGo(git)
	if err != nil {
		fmt.Println("Error:", err)
		os.Exit(1)
	}
	goHandler.SetSumDBClient(&gitmod.HTTPSumDB{})
	goHandler.SetKeepReplaces(opts.KeepReplaces)
	goHandler.SetWorkspaceWave(opts.WorkspaceWave)
	say := func(a ...any) { fmt.Println(a...) }
	goHandler.SetServerCheck(deployment.CheckServer(say))
	goHandler.SetServerRelease(deployment.ReleaseToServer(say))

	if opts.CascadeOnly {
		summary, err := goHandler.CascadeHead("")
		if err != nil {
			fmt.Println("Cascade failed:", err)
			os.Exit(1)
		}
		fmt.Println(summary.Summary)
		return
	}

	// Run Push with parsed options
	summary, err := goHandler.Push(opts.Message, opts.Tag, false, opts.SkipRace, opts.NoCascade, false, false, false, "")
	if err != nil {
		fmt.Println("Push failed:", err)
		os.Exit(1)
	}

	fmt.Println(summary.Summary)
}
