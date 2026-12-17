package main

import (
	"fmt"
	gitmod "webtyp.com/git"
	"os"
	"strconv"

	"webtyp.com/devflow"
)

func main() {
	devflow.MaybeRunStyleTool()
	usage := func() {
		fmt.Println("Usage: gotest [-t seconds] [-no-cache] [-no-stories] [-pentest] [go test flags]")
		fmt.Println()
		fmt.Println("No args: Full test suite (vet, style, race, cover, wasm, browser, stories, badges)")
		fmt.Println("With args: Pass flags to 'go test' (no vet/wasm/stories/badges/cache)")
		fmt.Println()
		fmt.Println("Options (single - or double -- accepted):")
		fmt.Println("  -t N         Per-package timeout in seconds (default: 30)")
		fmt.Println("  -no-cache    Force re-execution of tests, skipping cache")
		fmt.Println("  -no-stories  Skip E2E user stories (//go:build stories); by default stories run when present")
		fmt.Println("  -skip-race   Skip -race detector")
		fmt.Println("  -no-badges   Skip README badge regeneration")
		fmt.Println("  -pentest     Run E2E pentest stories (//go:build pentest) and govulncheck")
		fmt.Println("  -all         Run all tests including integration tests (sets timeout to 60s)")
		fmt.Println("  -tinygo      Compile the WASM suite with TinyGo instead of the Go toolchain")
		fmt.Println("               (slow: TinyGo goes through LLVM. Requires tinygo installed.)")
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Println("  gotest              # Full suite (incl. stories if present), 30s timeout")
		fmt.Println("  gotest -no-stories  # Full suite without E2E stories")
		fmt.Println("  gotest -all         # Full suite + integration, 60s timeout")
		fmt.Println("  gotest -no-cache    # Force re-run full suite")
		fmt.Println("  gotest -t 120       # Full suite, 120s timeout")
		fmt.Println("  gotest -run TestFoo # Run specific test, 30s timeout")
		fmt.Println("  gotest -bench .     # Run benchmarks")
	}

	_, _, isHelp := devflow.ParseCLIArgs(os.Args)
	if isHelp {
		usage()
		os.Exit(0)
	}

	// Extract flags (accept both -flag and --flag, matching Go's flag package)
	timeoutSec := 0
	noCache := false
	runAll := false
	useTinygo := false
	skipStories := false
	skipRace := false
	skipBadges := false
	runPentest := false
	var customArgs []string
	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		flag := args[i]
		if len(flag) > 2 && flag[0] == '-' && flag[1] == '-' {
			flag = flag[1:]
		}
		if flag == "-t" && i+1 < len(args) {
			if v, err := strconv.Atoi(args[i+1]); err == nil && v > 0 {
				timeoutSec = v
			}
			i++ // skip value
		} else if flag == "-no-cache" {
			noCache = true
		} else if flag == "-no-stories" {
			skipStories = true
		} else if flag == "-skip-race" {
			skipRace = true
		} else if flag == "-no-badges" {
			skipBadges = true
		} else if flag == "-pentest" {
			runPentest = true
			noCache = true
		} else if flag == "-all" {
			runAll = true
		} else if flag == "-tinygo" {
			useTinygo = true
			noCache = true // a cached Go-toolchain result would mask the TinyGo run
		} else {
			customArgs = append(customArgs, args[i])
		}
	}

	// Set default timeout if not specified
	if timeoutSec == 0 {
		if runAll {
			timeoutSec = 60
		} else {
			timeoutSec = 30
		}
	}

	git, err := gitmod.NewGit()
	if err != nil {
		fmt.Println("Error:", err)
		os.Exit(1)
	}
	goHandler, err := devflow.NewGo(git)
	if err != nil {
		fmt.Println("Error:", err)
		os.Exit(1)
	}

	goHandler.UseTinygo(useTinygo)

	summary, err := goHandler.Test(devflow.TestOptions{
		Args:        customArgs,
		Timeout:     timeoutSec,
		NoCache:     noCache,
		RunAll:      runAll,
		SkipRace:    skipRace,
		SkipStories: skipStories,
		SkipBadges:  skipBadges,
		RunPentest:  runPentest,
	})
	if err != nil {
		fmt.Println("Tests failed:", err)
		os.Exit(1)
	}

	fmt.Println(summary)
}
