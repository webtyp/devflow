package devflow

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"webtyp.com/command"
	gitmod "webtyp.com/git"
)

// GoTestCmdFn creates the command used to run 'go test'. Override in tests to avoid
// launching a real nested go test subprocess (e.g. from Release→Push→Test).
var GoTestCmdFn = testCommand

// TestOptions configures a test run. The zero value runs the full suite with
// the race detector, the default timeout, and the build cache enabled.
type TestOptions struct {
	Args        []string // extra `go test` arguments; nil or empty = full suite
	SkipRace    bool     // omit -race
	Timeout     int      // seconds; 0 = the package default
	NoCache     bool     // add -count=1
	RunAll      bool     // include the packages normally skipped
	SkipStories bool     // omit E2E user stories (//go:build stories); false = run by default when present
	SkipBadges  bool     // omit README badge regeneration
	RunPentest  bool     // run E2E pentest stories (//go:build pentest) and govulncheck
}

// Test executes the test suite for the project. The zero TestOptions runs the
// full suite with -race, the default timeout, and the build cache enabled.
func (g *Go) Test(opts TestOptions) (string, error) {
	customArgs := opts.Args
	skipRace := opts.SkipRace
	timeoutSec := opts.Timeout
	noCache := opts.NoCache
	runAll := opts.RunAll

	if timeoutSec <= 0 {
		timeoutSec = 30
	}

	hasCustomArgs := len(customArgs) > 0

	// Detect Module Name
	moduleName, err := getModuleName(g.rootDir)
	if err != nil {
		return "", fmt.Errorf("error: %v", err)
	}

	// Check cache only for full suite runs
	if !hasCustomArgs && !noCache && !opts.RunPentest {
		cache := gitmod.NewTestCache(g.rootDir)
		if cache.IsCacheValid() {
			g.printBehindCascadeFailuresForDir(g.rootDir)
			return cache.GetCachedMessage(), nil
		}
	}

	// Coordinate concurrent gotest processes based on current host RAM & CPUs (D4).
	acquired, _, _ := AcquireGoTestSlot(context.Background(), 0)
	var releaseOnce sync.Once
	releaseSlot := func() { releaseOnce.Do(acquired) }
	defer releaseSlot()

	if opts.RunPentest {
		return g.runPentestSuite(timeoutSec)
	}

	// Branch based on whether custom args are provided
	if hasCustomArgs {
		return g.runCustomTests(customArgs, moduleName, timeoutSec, runAll)
	}

	// Full test suite (run all phases)
	return g.runFullTestSuite(moduleName, skipRace, timeoutSec, noCache, runAll, opts.SkipStories, opts.SkipBadges, releaseSlot)
}

// runFullTestSuite executes the complete test suite (vet, race, cover, wasm, stories, badges)
// releaseSlot gives back this process's host slot (idempotent): the stories pass waits for the whole host instead.
func (g *Go) runFullTestSuite(moduleName string, skipRace bool, timeoutSec int, noCache bool, runAll bool, skipStories bool, skipBadges bool, releaseSlot func()) (string, error) {
	// Check cache - if code hasn't changed since last successful test, return cached result
	if !noCache {
		cache := gitmod.NewTestCache(g.rootDir)
		if cache.IsCacheValid() {
			return cache.GetCachedMessage(), nil
		}
	}

	start := time.Now()

	// Initialize Status
	testStatus := "Failed"
	coveragePercent := "0"
	raceStatus := "Detected"
	vetStatus := "Issues"

	var msgs []string
	addMsg := func(ok bool, msg string) {
		symbol := "✅"
		if !ok {
			symbol = "❌"
		}
		msgs = append(msgs, fmt.Sprintf("%s %s", msg, symbol))
	}

	// Parallel Phase 1: Vet + WASM detection
	var wg1 sync.WaitGroup
	var vetOutput string
	var vetErr error
	var enableWasmTests bool
	var rootWasmPkgs []string // set when only frontend/ has browser tests: the packages the browser pass runs
	var styleOutput string
	var styleFailed bool
	var styleErr error

	// The native passes never build frontend/ (BUILD_DESTINATIONS D26): it only exists for js/wasm and the browser
	// pass checks it. A module without frontend/ keeps "./...".
	nativePkgs, frontendPkgs := nativePackages(g.rootDir, runAll)

	wg1.Add(3)

	// Style: staticcheck SA, S and QF checks (async, see style.go)
	go func() {
		defer wg1.Done()
		styleOutput, styleFailed, styleErr = g.runStyle(runAll, nativePkgs)
	}()

	// Go Vet (async): native packages natively, frontend/ for js/wasm
	go func() {
		defer wg1.Done()
		tagArgs := []string{}
		if runAll {
			tagArgs = append(tagArgs, "-tags=integration")
		}
		if len(nativePkgs) > 0 {
			vetOutput, vetErr = command.RunInDir(g.rootDir, "go", append(append([]string{"vet"}, tagArgs...), nativePkgs...)...)
		}
		if len(frontendPkgs) > 0 && vetErr == nil {
			cmd := exec.Command("go", append(append([]string{"vet"}, tagArgs...), frontendPkgs...)...)
			cmd.Dir = g.rootDir
			cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")
			out, err := cmd.CombinedOutput()
			vetOutput += string(out)
			vetErr = err
		}
	}()

	// Check for WASM test files (async): wasm-only test files, or tests in a frontend/ package
	go func() {
		defer wg1.Done()
		enableWasmTests = g.wasmEnabledIn(g.rootDir, runAll)
		if !enableWasmTests && len(frontendPkgs) > 0 {
			// Only frontend/ asks for the browser: the browser pass runs frontend/ alone (D26, each folder on its
			// platform); the shared root and tests/ already ran natively and may read the disk.
			pkgs, _ := g.listWasmTestPackages(g.rootDir, runAll)
			for _, p := range pkgs {
				if hasElement(p, frontendFolder) {
					rootWasmPkgs = append(rootWasmPkgs, p)
				}
			}
			enableWasmTests = len(rootWasmPkgs) > 0
		}
	}()

	wg1.Wait()

	// Process vet results
	if vetErr != nil {
		// Check if it's just "no packages" error (WASM-only projects)
		if noPackagesToVet(vetOutput) {
			vetStatus = "OK"
			addMsg(true, "vet")
		} else {
			vetStatus = "Issues"
			// Filter unsafe.Pointer warnings
			lines := strings.Split(vetOutput, "\n")
			var filteredLines []string
			for _, line := range lines {
				if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") { // Ignore comments/empty
					continue
				}
				if !strings.Contains(line, "possible misuse of unsafe.Pointer") {
					filteredLines = append(filteredLines, line)
				}
			}

			if len(filteredLines) > 0 {
				addMsg(false, "vet")
			} else {
				vetStatus = "OK"
				addMsg(true, "vet")
			}
		}
	} else {
		vetStatus = "OK"
		addMsg(true, "vet")
	}

	// Style result (the step ran in phase 1). The final gate below fails the suite on styleFailed;
	// testStatus is not set here because EvaluateTestResults reassigns it.
	if extra := checkBrowserLayoutAndSyscallJS(g.rootDir); extra != "" {
		styleFailed = true
		if styleOutput != "" {
			styleOutput += "\n" + extra
		} else {
			styleOutput = extra
		}
	}
	if styleErr != nil {
		styleFailed = true
		styleOutput = styleErr.Error()
	}
	addMsg(!styleFailed, "style")
	if styleFailed {
		g.consoleOutput(styleOutput)
	}

	// Run tests with coverage and optional race detection
	// go test ./... automatically discovers all packages with tests
	var testErr error
	var testOutput string

	// Watchdog and backstop timeout semantincs:
	// -t N now means "max N seconds per test stall"
	// backstop is 10x larger to catch overall package hangs
	timeoutFlag := fmt.Sprintf("-timeout=%ds", timeoutSec*10)

	tmpCovDir, _ := os.MkdirTemp("", "gotest-cov")
	defer os.RemoveAll(tmpCovDir)
	coverProfilePath := fmt.Sprintf("%s/cover.out", tmpCovDir)
	coverPkgs := "./..."
	if len(frontendPkgs) > 0 {
		coverPkgs = strings.Join(nativePkgs, ",")
	}
	testArgs := []string{"test", "-v", "-cover", "-coverpkg=" + coverPkgs, fmt.Sprintf("-coverprofile=%s", coverProfilePath), "-count=1", timeoutFlag}

	if runAll {
		testArgs = append(testArgs, "-tags=integration")
	}

	testArgs = append(testArgs, nativePkgs...)
	if !skipRace {
		testArgs = append(testArgs[:1], append([]string{"-race"}, testArgs[1:]...)...)
	}

	// Watchdog setup
	testCtx, testCancel := context.WithCancel(context.Background())
	defer testCancel()

	var watchdogFired bool
	wd := NewWatchdog(time.Duration(timeoutSec)*time.Second, func() {
		watchdogFired = true
		testCancel()
	})
	wd.Start()
	defer wd.Stop()

	testCmd := GoTestCmdFn(testCtx, g.rootDir, "go", testArgs...)

	testBuffer := &bytes.Buffer{}

	testFilter := NewConsoleFilter(g.consoleOutput)

	testPipe := &paramWriter{
		write: func(p []byte) (n int, err error) {
			s := string(p)
			testBuffer.Write(p)
			testFilter.Add(s)
			wd.Add(s)
			return len(p), nil
		},
	}

	testCmd.Stdout = testPipe
	testCmd.Stderr = testPipe
	testErr = testCmd.Run()

	// Run tests in submodule directories (own go.mod — not reached by ./...)
	// Pass -coverpkg pointing to the parent module so coverage reflects the actual code under test,
	// and -coverprofile so the result survives as data. Without the profile the submodule's
	// coverage exists only as text in the log, the reported number comes from the root profile
	// alone, and a repo that keeps its suite in tests/ reports a fraction of its real coverage.
	covPkgFlag := fmt.Sprintf("-coverpkg=%s/...", moduleName)
	var subProfiles []string
	for i, subDir := range findSubModuleDirs(g.rootDir) {
		subProfile := fmt.Sprintf("%s/cover-sub%d.out", tmpCovDir, i)
		subProfiles = append(subProfiles, subProfile)
		subArgs := []string{"test", "-v", "-cover", covPkgFlag, fmt.Sprintf("-coverprofile=%s", subProfile), "-count=1", timeoutFlag, "./..."}
		if !skipRace {
			subArgs = append([]string{"test", "-race"}, subArgs[1:]...)
		}
		if runAll {
			subArgs = append(subArgs[:len(subArgs)-1], "-tags=integration", "./...")
		}

		subCtx, subCancel := context.WithCancel(context.Background())
		defer subCancel()

		// Re-initialize watchdog for submodule run
		wd = NewWatchdog(time.Duration(timeoutSec)*time.Second, func() {
			watchdogFired = true
			subCancel()
		})
		wd.Start()

		subCmd := GoTestCmdFn(subCtx, subDir, "go", subArgs...)
		subCmd.Stdout = testPipe
		subCmd.Stderr = testPipe
		if err := subCmd.Run(); err != nil && testErr == nil {
			testErr = err
		}
		wd.Stop()
	}

	testFilter.Flush()

	testOutput = testBuffer.String()

	// Detect process-level timeout (killed by watchdog or backstop)
	if testCtx.Err() == context.Canceled && watchdogFired {
		culprits := wd.Culprits()
		if len(culprits) > 0 {
			for _, name := range culprits {
				addMsg(false, fmt.Sprintf("timeout: %s stalled >%ds (no progress)", name, timeoutSec))
			}
		} else {
			addMsg(false, fmt.Sprintf("timeout: stall detected (>%ds)", timeoutSec))
		}
		testStatus = "Failed"
	} else if testCtx.Err() == context.DeadlineExceeded {
		addMsg(false, fmt.Sprintf("timeout: package exceeded %ds total (backstop)", timeoutSec*10))
		testStatus = "Failed"
	}

	// Process test results
	var stdTestsRan bool
	testStatus, raceStatus, stdTestsRan, msgs = EvaluateTestResults(testErr, testOutput, moduleName, msgs, skipRace)

	// Dev pass: code behind //go:build dev is invisible to the run above. When
	// the module has any, run the suite once more with -tags dev so that code
	// stays tested instead of rotting unseen.
	if hasTaggedFiles(g.rootDir, devTag) {
		devOut, devFailed := g.runDevPass(timeoutFlag)
		if devFailed {
			addMsg(false, "dev tests")
			testStatus = "Failed"
			g.consoleOutput(devOut)
		} else {
			addMsg(true, "dev tests")
		}
	}

	// If no stdlib tests ran because the module only builds for js/wasm, enable WASM
	// (if not already enabled). A module with no Go code at all is not WASM-only.
	if !stdTestsRan && IsWasmOnlyModule(testOutput, g.wasmPackageList(g.rootDir)) {
		enableWasmTests = true
		g.log("No stdlib tests matched/run (WASM-only module), skipping stdlib tests...")
	}

	// Process coverage results from the profiles generated during the test runs above.
	// The submodule profiles are merged in: their tests exercise this module's code, so
	// leaving them out reports only what the root packages' own tests covered.
	if stdTestsRan {
		profilePath := coverProfilePath
		if len(subProfiles) > 0 {
			merged := fmt.Sprintf("%s/cover-merged.out", tmpCovDir)
			if mergeCoverProfiles(merged, append([]string{coverProfilePath}, subProfiles...)...) {
				profilePath = merged
			}
		}
		if cov := exactCoverageFromProfile(profilePath); cov != "" && cov != "0" && cov != "0.0" {
			coveragePercent = cov
		} else {
			coveragePercent = calculateAverageCoverage(testOutput)
		}
	}

	// WASM Tests
	var wasmDirs []string
	if enableWasmTests {
		wasmDirs = append(wasmDirs, g.rootDir)
	}
	for _, subDir := range findSubModuleDirs(g.rootDir) {
		if g.wasmEnabledIn(subDir, runAll) {
			wasmDirs = append(wasmDirs, subDir)
		}
	}

	var wasmTestOutput string
	if len(wasmDirs) > 0 {
		if err := g.installWasmBrowserTest(); err != nil {
			addMsg(false, "WASM tests skipped (setup failed)")
		} else {
			covPkgFlag := fmt.Sprintf("-coverpkg=%s/...", moduleName)
			var anyWasmFailed bool
			for _, dir := range wasmDirs {
				coverPkg := "./..."
				if dir != g.rootDir {
					coverPkg = covPkgFlag
				}
				var only []string
				if dir == g.rootDir {
					only = rootWasmPkgs
				}
				res := g.runWasmIn(dir, coverPkg, only, runAll, timeoutSec)
				wasmTestOutput += res.output + "\n"

				rel, _ := filepath.Rel(g.rootDir, dir)
				rel = filepath.ToSlash(rel)

				if len(res.timedOut) > 0 {
					for _, entry := range res.timedOut {
						addMsg(false, "timeout: "+entry)
					}
					testStatus = "Failed"
					anyWasmFailed = true
				} else if res.failed {
					if dir == g.rootDir {
						addMsg(false, "wasm")
					} else {
						addMsg(false, "wasm "+rel)
					}
					testStatus = "Failed"
					anyWasmFailed = true
				} else {
					if res.coverage != "0" && res.coverage != "" {
						wVal, _ := strconv.ParseFloat(res.coverage, 64)
						nVal, _ := strconv.ParseFloat(coveragePercent, 64)
						if wVal > nVal {
							coveragePercent = res.coverage
						}
					}
				}
			}

			if !anyWasmFailed {
				addMsg(true, "wasm")
				if testStatus != "Failed" {
					testStatus = "Passing"
				}
			}
		}
	}

	edgeMainExists := checkFileExists(filepath.Join(g.rootDir, filepath.FromSlash(edgeMainDir), mainFile))
	browserMainExists := checkFileExists(filepath.Join(g.rootDir, filepath.FromSlash(browserMainDir), mainFile))

	// Worker pass: web/edge/main.go is the Cloudflare Worker main.
	// No test runs it, so vet it for js/wasm: that compiles the Worker and all it imports.
	if edgeMainExists {
		out, failed := g.vetWebMain(edgeMainDir)
		addMsg(!failed, workerPassLabel)
		if failed {
			testStatus = "Failed"
			g.consoleOutput(out)
		}
	}

	// Sitec pass: builds the page and edge scripts without writing, catching crossed sides.
	if browserMainExists || edgeMainExists {
		failed := false
		if err := g.installSitec(); err != nil {
			failed = true
			g.consoleOutput("sitec check: " + err.Error())
		} else if out, f := g.runSitecCheck(); f {
			failed = true
			g.consoleOutput(out)
		}
		addMsg(!failed, sitecPassLabel)
		if failed {
			testStatus = "Failed"
		}
	}

	// Browser pass: the browser main exists. The tests run in headless Chrome; the browser main is vetted too.
	if browserMainExists {
		failed := false
		if err := g.installWasmBrowserTest(); err != nil {
			failed = true
			g.consoleOutput("browser tests: wasmbrowsertest setup failed: " + err.Error())
		}
		if !failed {
			if out, f := g.vetWebMain(browserMainDir); f {
				failed = true
				g.consoleOutput(out)
			}
		}
		if !failed {
			for _, dir := range append([]string{g.rootDir}, findSubModuleDirs(g.rootDir)...) {
				if out, f := g.runBrowserTests(dir, runAll, timeoutSec); f {
					failed = true
					g.consoleOutput(out)
				}
			}
		}
		addMsg(!failed, browserPassLabel)
		if failed {
			testStatus = "Failed"
		}
	}

	// A library that ships a Web Worker proves it in a real page (GOPUSH_GATES D7): no tests/browser/, no green.
	if shipsWebWorker(g.rootDir) && !hasBrowserSiteTests(g.rootDir) {
		addMsg(false, siteTestsPassLabel)
		testStatus = "Failed"
		g.consoleOutput(webWorkerWithoutPageTests)
	}

	// Page tests (GOPUSH_GATES D1): tests/browser/ is a module of its own that opens Chrome through apptest.
	if hasBrowserSiteTests(g.rootDir) {
		out, failed := g.runBrowserSiteTests(timeoutSec)
		addMsg(!failed, siteTestsPassLabel)
		if failed {
			testStatus = "Failed"
			g.consoleOutput(out)
		}
	}

	// E2E user stories (//go:build stories): run by default whenever the repo defines them (D1).
	// They run last and alone on the host: every other gate of this run is done, and no other gotest runs meanwhile.
	if !skipStories && hasStoriesTests(g.rootDir) {
		releaseSlot()
		releaseHost, _ := acquireGoTestHost(context.Background())
		out, failed := g.runStoriesTests(timeoutSec)
		releaseHost()
		addMsg(!failed, storiesPassLabel)
		if failed {
			testStatus = "Failed"
			g.consoleOutput(out)
		}
	}

	// Domain tests index: docs/TESTS.md lists every Test function, and every row points to one.
	if report, err := CheckTestsIndex(g.rootDir); err != nil {
		addMsg(false, testsIndexLabel)
		testStatus = "Failed"
		g.consoleOutput(err.Error())
	} else if report.Present { // the index is optional: without docs/TESTS.md, say nothing
		addMsg(len(report.Problems) == 0, testsIndexLabel)
		if len(report.Problems) > 0 {
			testStatus = "Failed"
			g.consoleOutput(strings.Join(report.Problems, "\n"))
		}
	}

	// The three places of the repo (BUILD_DESTINATIONS D28): a warning until the ecosystem's list is empty (D29); a
	// browser tag (D24) already fails.
	if sides, err := CheckSides(g.rootDir); err == nil && len(sides.Problems) > 0 {
		if sidesAreErrors || sides.HasBrowserTag {
			addMsg(false, sidesLabel)
			testStatus = "Failed"
		} else {
			msgs = append(msgs, fmt.Sprintf("%s ⚠️ %d", sidesLabel, len(sides.Problems)))
		}
		g.consoleOutput(strings.Join(sides.Problems, "\n"))
	}
	if sides, err := CheckSides(g.rootDir); err == nil && len(sides.TestTagNotices) > 0 {
		msgs = append(msgs, fmt.Sprintf("%s ⚠️ %d", sidesLabel, len(sides.TestTagNotices)))
		g.consoleOutput(strings.Join(sides.TestTagNotices, "\n"))
	}

	// Report consolidated coverage
	if coveragePercent != "0" {
		msgs = append(msgs, "coverage: "+coveragePercent+"%")
	}

	// Detect slowest test across stdlib and WASM outputs
	allTestOutput := testOutput + "\n" + wasmTestOutput
	if name, dur := FindSlowestTest(allTestOutput, 2.0); name != "" {
		g.consoleOutput(fmt.Sprintf("⚠️ slow: %s (%.1fs)", name, dur))
	}

	// Detect timed out tests
	if timedOut := FindTimedOutTests(allTestOutput); len(timedOut) > 0 {
		for _, name := range timedOut {
			addMsg(false, fmt.Sprintf("timeout: %s (exceeded %ds)", name, timeoutSec))
		}
	}

	g.printBehindCascadeFailuresForDir(g.rootDir)

	// Return error if tests or vet failed
	summary := fmt.Sprintf("%s%s (%.1fs)", strings.Join(msgs, ", "), g.currentTagSuffix(), time.Since(start).Seconds())
	if testStatus == "Failed" || vetStatus == "Issues" || styleFailed {
		return summary, fmt.Errorf("%s", summary)
	}

	// Badges
	if !skipBadges {
		licenseType := "MIT"
		goVer := GetGoVersion()

		bh := NewBadges()
		bh.SetRootDir(g.rootDir)
		bh.SetLog(g.log)
		if err := bh.updateBadges("README.md", licenseType, goVer, testStatus, coveragePercent, raceStatus, vetStatus, true); err != nil {
			g.log("Warning: failed to update badges:", err)
		}
	}

	// Save test cache on success (for gopush optimization)
	// We save even if noCache=true, because this was a valid run
	cache := gitmod.NewTestCache(g.rootDir)
	if err := cache.SaveCache(summary); err != nil {
		g.log("Warning: failed to save test cache:", err)
	}

	return summary, nil
}

// runCustomTests executes tests with custom go test flags (fast path)
// Skips vet, badges, and cache, but runs WASM tests if detected
func (g *Go) runCustomTests(customArgs []string, moduleName string, timeoutSec int, runAll bool) (string, error) {
	start := time.Now()
	var msgs []string
	addMsg := func(ok bool, msg string) {
		symbol := "✅"
		if !ok {
			symbol = "❌"
		}
		msgs = append(msgs, fmt.Sprintf("%s %s", msg, symbol))
	}

	// Detect WASM tests in parallel with stdlib tests preparation
	var wg sync.WaitGroup
	var enableWasmTests bool

	wg.Add(1)
	go func() {
		defer wg.Done()
		enableWasmTests = g.wasmEnabledIn(g.rootDir, runAll)
	}()

	// Inject timeout if user didn't already pass -timeout
	// Use -v for watchdog to work, ConsoleFilter will suppress the noise
	if !HasVFlag(customArgs) {
		customArgs = append([]string{"-v"}, customArgs...)
	}

	// Parse custom timeout if present
	for _, arg := range customArgs {
		if strings.HasPrefix(arg, "-t=") {
			if t, err := strconv.Atoi(strings.TrimPrefix(arg, "-t=")); err == nil {
				timeoutSec = t
			}
		} else if strings.HasPrefix(arg, "-timeout=") {
			// Try to parse go's duration format
			dStr := strings.TrimPrefix(arg, "-timeout=")
			if d, err := time.ParseDuration(dStr); err == nil {
				timeoutSec = int(d.Seconds())
			}
		}
	}

	timeoutFlag := fmt.Sprintf("-timeout=%ds", timeoutSec*10)
	if !HasTimeoutFlag(customArgs) {
		customArgs = append(customArgs, timeoutFlag)
	}

	// Build command: go test <customArgs> ./...
	testArgs := append([]string{"test"}, customArgs...)
	if runAll {
		testArgs = append(testArgs, "-tags=integration")
	}
	testArgs = append(testArgs, "./...")

	customCtx, customCancel := context.WithCancel(context.Background())
	defer customCancel()

	var watchdogFired bool
	wd := NewWatchdog(time.Duration(timeoutSec)*time.Second, func() {
		watchdogFired = true
		customCancel()
	})
	wd.Start()
	defer wd.Stop()

	testCmd := GoTestCmdFn(customCtx, g.rootDir, "go", testArgs...)
	testBuffer := &bytes.Buffer{}

	// CRITICAL: Keep ConsoleFilter for clean output
	testFilter := NewConsoleFilter(g.consoleOutput)
	testPipe := &paramWriter{
		write: func(p []byte) (n int, err error) {
			s := string(p)
			testBuffer.Write(p)
			testFilter.Add(s)
			wd.Add(s)
			return len(p), nil
		},
	}

	testCmd.Stdout = testPipe
	testCmd.Stderr = testPipe
	testErr := testCmd.Run()

	// Run tests in submodule directories (own go.mod — not reached by ./...)
	for _, subDir := range findSubModuleDirs(g.rootDir) {
		subArgs := append([]string{"test"}, customArgs...)
		if runAll {
			subArgs = append(subArgs, "-tags=integration")
		}
		subArgs = append(subArgs, "./...")

		subCtx, subCancel := context.WithCancel(context.Background())
		defer subCancel()

		// Re-initialize watchdog for submodule run
		wd = NewWatchdog(time.Duration(timeoutSec)*time.Second, func() {
			watchdogFired = true
			subCancel()
		})
		wd.Start()

		subCmd := GoTestCmdFn(subCtx, subDir, "go", subArgs...)
		subCmd.Stdout = testPipe
		subCmd.Stderr = testPipe
		if err := subCmd.Run(); err != nil && testErr == nil {
			testErr = err
		}
		wd.Stop()
	}

	testFilter.Flush()

	testOutput := testBuffer.String()

	// Detect process-level timeout
	customTestStatus := "Failed"
	if customCtx.Err() == context.Canceled && watchdogFired {
		culprits := wd.Culprits()
		if len(culprits) > 0 {
			for _, name := range culprits {
				addMsg(false, fmt.Sprintf("timeout: %s stalled >%ds (no progress)", name, timeoutSec))
			}
		} else {
			addMsg(false, fmt.Sprintf("timeout: stall detected (>%ds)", timeoutSec))
		}
	} else if customCtx.Err() == context.DeadlineExceeded {
		addMsg(false, fmt.Sprintf("timeout: package exceeded %ds total (backstop)", timeoutSec*10))
	} else {
		customTestStatus = "" // Not a context-triggered failure
	}

	// Wait for WASM detection to complete
	wg.Wait()

	// Process stdlib test results (without race detection reporting)
	testStatus, _, stdTestsRan, msgs := EvaluateTestResults(testErr, testOutput, moduleName, msgs, false)
	if customTestStatus != "" {
		testStatus = customTestStatus
	}

	// Initialize coveragePercent for custom runs (not calculated for stdlib in fast path usually, but we need it for comparison)
	coveragePercent := "0"

	// Process coverage if std tests ran (fast path: use average from output)
	if stdTestsRan {
		coveragePercent = calculateAverageCoverage(testOutput)
	}

	// Remove "race detection ok" message since we're not forcing -race in custom args
	// (user can add -race explicitly if desired)
	var filteredMsgs []string
	for _, msg := range msgs {
		if !strings.Contains(msg, "race detection ok") {
			filteredMsgs = append(filteredMsgs, msg)
		}
	}
	msgs = filteredMsgs

	// If no stdlib tests ran because the module only builds for js/wasm, enable WASM.
	// A module with no Go code at all is not WASM-only.
	if !stdTestsRan && IsWasmOnlyModule(testOutput, g.wasmPackageList(g.rootDir)) {
		enableWasmTests = true
		g.log("No stdlib tests matched/run (WASM-only module), attempting WASM tests...")
	}

	// Run WASM tests with same custom args (excluding -race)
	var wasmCustomDirs []string
	if enableWasmTests {
		wasmCustomDirs = append(wasmCustomDirs, g.rootDir)
	}
	for _, subDir := range findSubModuleDirs(g.rootDir) {
		if g.wasmEnabledIn(subDir, runAll) {
			wasmCustomDirs = append(wasmCustomDirs, subDir)
		}
	}

	// Build WASM test command with custom args, filtering out -race (not supported in WASM)
	var wasmArgs []string
	for _, arg := range customArgs {
		if arg != "-race" {
			wasmArgs = append(wasmArgs, arg)
		}
	}
	// Inject timeout for WASM tests too
	if !HasTimeoutFlag(wasmArgs) {
		wasmArgs = append(wasmArgs, timeoutFlag)
	}

	if len(wasmCustomDirs) > 0 {
		if err := g.installWasmBrowserTest(); err != nil {
			addMsg(false, "WASM tests skipped (setup failed)")
		} else {

			// Always add -count=1 for WASM to enforce consistent behavior (no caching)
			// unless user already specified it.
			hasCount := false
			for _, arg := range wasmArgs {
				if strings.Contains(arg, "-count") {
					hasCount = true
					break
				}
			}
			if !hasCount {
				wasmArgs = append(wasmArgs, "-count=1")
			}

			wasmTestArgs := append([]string{"test", "-exec", "wasmbrowsertest"}, wasmArgs...)
			if runAll {
				wasmTestArgs = append(wasmTestArgs, "-tags=integration")
			}
			wasmTestArgs = append(wasmTestArgs, "./...")

			var anyWasmFailed bool
			for _, dir := range wasmCustomDirs {
				rel, _ := filepath.Rel(g.rootDir, dir)
				rel = filepath.ToSlash(rel)

				wasmCtx, wasmCancel := context.WithTimeout(context.Background(), time.Duration(timeoutSec+10)*time.Second)
				wasmCmd := GoTestCmdFn(wasmCtx, dir, "go", wasmTestArgs...)
				wasmCmd.Env = os.Environ()
				wasmCmd.Env = append(wasmCmd.Env, "GOOS=js", "GOARCH=wasm")

				var wasmOut bytes.Buffer
				wasmFilter := NewConsoleFilter(g.consoleOutput)
				wasmPipe := &paramWriter{
					write: func(p []byte) (n int, err error) {
						s := string(p)
						wasmOut.Write(p)
						wasmFilter.Add(s)
						return len(p), nil
					},
				}

				wasmCmd.Stdout = wasmPipe
				wasmCmd.Stderr = wasmPipe

				err := wasmCmd.Run()
				wasmFilter.Flush()

				if wasmCtx.Err() == context.DeadlineExceeded {
					wOutput := wasmOut.String()
					timedOut := FindTimedOutTests(wOutput)
					if dir == g.rootDir && len(timedOut) == 0 {
						timedOut = g.findWasmTimeoutCulprit(timeoutSec)
					}
					if len(timedOut) > 0 {
						for _, name := range timedOut {
							addMsg(false, fmt.Sprintf("timeout: %s (exceeded %ds)", name, timeoutSec))
						}
					} else if dir == g.rootDir {
						addMsg(false, fmt.Sprintf("timeout: wasm tests exceeded %ds", timeoutSec))
					} else {
						addMsg(false, fmt.Sprintf("timeout: wasm tests in %s exceeded %ds", rel, timeoutSec))
					}
					testStatus = "Failed"
					anyWasmFailed = true
				} else if err != nil {
					if dir == g.rootDir {
						addMsg(false, "wasm")
					} else {
						addMsg(false, "wasm "+rel)
					}
					testStatus = "Failed"
					anyWasmFailed = true
				} else {
					wOutput := wasmOut.String()
					wCov := calculateAverageCoverage(wOutput)
					if wCov != "0" {
						wVal, _ := strconv.ParseFloat(wCov, 64)
						nVal, _ := strconv.ParseFloat(coveragePercent, 64)
						if wVal > nVal {
							coveragePercent = wCov
						}
					}
				}
				wasmCancel()
			}

			if !anyWasmFailed {
				addMsg(true, "wasm")
			}
		}
	}

	// Report consolidated coverage if available (and not 0)
	if coveragePercent != "0" {
		msgs = append(msgs, "coverage: "+coveragePercent+"%")
	}

	g.printBehindCascadeFailuresForDir(g.rootDir)

	summary := fmt.Sprintf("%s%s (%.1fs)", strings.Join(msgs, ", "), g.currentTagSuffix(), time.Since(start).Seconds())
	if testStatus == "Failed" {
		return summary, fmt.Errorf("%s", summary)
	}

	// NO cache save, NO badges (as requested)
	return summary, nil
}

// currentTagSuffix returns " <latest-git-tag>" for appending to a summary line,
// or "" if no git handler is configured or no tag exists yet.
func (g *Go) currentTagSuffix() string {
	if g.git == nil {
		return ""
	}
	tag, err := g.git.GetLatestTag()
	if err != nil || tag == "" {
		return ""
	}
	return " " + tag
}

// findSubModuleDirs returns immediate subdirectories that contain their own go.mod.
// go test ./... does not cross module boundaries, so callers must run tests in each separately.
func findSubModuleDirs(rootDir string) []string {
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		sub := filepath.Join(rootDir, e.Name())
		if _, err := os.Stat(filepath.Join(sub, "go.mod")); err == nil {
			dirs = append(dirs, sub)
		}
	}
	return dirs
}

// testCommand creates an exec.Cmd with graceful timeout handling.
// On timeout: sends SIGINT first (lets the process flush output), then SIGKILL after 5s.
func testCommand(ctx context.Context, dir string, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Cancel = func() error {
		return cmd.Process.Signal(os.Interrupt)
	}
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

type paramWriter struct {
	write func(p []byte) (n int, err error)
}

func (p *paramWriter) Write(b []byte) (n int, err error) {
	return p.write(b)
}

// FindSlowestTest parses -v test output and returns the name and duration of the slowest individual test
// across all packages if it exceeds the specified threshold.
func FindSlowestTest(output string, threshold float64) (string, float64) {
	// Parse individual test timing from -v output: --- PASS: TestName (2.00s)
	testRe := regexp.MustCompile(`--- (?:PASS|FAIL): (\S+) \((\d+(?:\.\d+)?)s\)`)
	var slowestName string
	var slowestTime float64

	for _, match := range testRe.FindAllStringSubmatch(output, -1) {
		t, err := strconv.ParseFloat(match[2], 64)
		if err != nil {
			continue
		}
		if t > slowestTime {
			slowestName = match[1]
			slowestTime = t
		}
	}

	if slowestTime >= threshold {
		return slowestName, slowestTime
	}
	return "", 0
}

func calculateAverageCoverage(output string) string {
	lines := strings.Split(output, "\n")

	// Map to store max coverage per package
	// If package name is unknown, use unique key to treat as separate
	pkgCoverage := make(map[string]float64)

	// Regex to parse: ok package_name time coverage: X% of statements [in target_package]
	// We want to group by the TARGET package if specified ("in target_package"),
	// otherwise by the test package.
	// Actually, if we use -coverpkg=./..., many tests cover the SAME target package.
	// We want the coverage OF the target package.
	// So if "in X" is present, use X. If not, use test package Y.

	// Regex for "coverage: X% of statements in PACKAGE"
	reWithPkg := regexp.MustCompile(`coverage:\s+(\d+(\.\d+)?)%\s+of\s+statements\s+in\s+(\S+)`)

	// Regex for simple "coverage: X%" (fallback)
	reSimple := regexp.MustCompile(`coverage:\s+(\d+(\.\d+)?)%`)

	for _, line := range lines {
		if strings.Contains(line, "[no test files]") {
			continue
		}

		// Try explicit target package first
		matchesPkg := reWithPkg.FindStringSubmatch(line)
		if len(matchesPkg) > 3 {
			val, _ := strconv.ParseFloat(matchesPkg[1], 64)
			pkg := matchesPkg[3]
			if val > pkgCoverage[pkg] {
				pkgCoverage[pkg] = val
			}
			continue
		}

		// Fallback to simple coverage (usually implies covering itself)
		// We need to find the package name from the "ok" line start if possible
		// Line format: "ok  package_name  time  coverage: ..."
		matchesSimple := reSimple.FindStringSubmatch(line)
		if len(matchesSimple) > 1 {
			val, _ := strconv.ParseFloat(matchesSimple[1], 64)

			// Try to extract package name from start of line
			fields := strings.Fields(line)
			pkg := ""
			if len(fields) >= 2 && fields[0] == "ok" {
				pkg = fields[1]
			} else {
				// If we can't determine package, use the line itself as unique key to avoid merging
				pkg = line
			}

			if val > pkgCoverage[pkg] {
				pkgCoverage[pkg] = val
			}
		}
	}

	if len(pkgCoverage) == 0 {
		return "0"
	}

	var total float64
	for _, val := range pkgCoverage {
		total += val
	}

	return fmt.Sprintf("%.1f", total/float64(len(pkgCoverage)))
}

// exactCoverageFromProfile reads a coverage profile and returns the total percentage.
// mergeCoverProfiles combines Go coverage profiles into dst and reports whether
// anything was written. Missing or empty sources are skipped, so a run with no
// submodules simply yields the root profile.
//
// Repeated blocks are COMBINED, not appended. A submodule run carries
// -coverpkg over the parent, so it reports the very same blocks the root run
// does; concatenating them would feed `go tool cover` each statement twice and
// halve the reported percentage.
func mergeCoverProfiles(dst string, srcs ...string) bool {
	type block struct {
		stmts string
		count int64
	}
	var mode string
	var order []string
	blocks := make(map[string]block)

	for _, src := range srcs {
		data, err := os.ReadFile(src)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if after, ok := strings.CutPrefix(line, "mode:"); ok {
				if mode == "" {
					mode = strings.TrimSpace(after)
				}
				continue
			}
			// "<file>:<startLine>.<col>,<endLine>.<col> <numStmts> <count>"
			fields := strings.Fields(line)
			if len(fields) != 3 {
				continue
			}
			key := fields[0]
			count, err := strconv.ParseInt(fields[2], 10, 64)
			if err != nil {
				continue
			}
			prev, seen := blocks[key]
			if !seen {
				order = append(order, key)
				blocks[key] = block{stmts: fields[1], count: count}
				continue
			}
			// "set" records presence (0/1), so combining is a max; "count" and
			// "atomic" record hits, so combining is a sum.
			if mode == "set" {
				if count > prev.count {
					prev.count = count
				}
			} else {
				prev.count += count
			}
			blocks[key] = prev
		}
	}

	if mode == "" || len(order) == 0 {
		return false
	}

	var b strings.Builder
	b.WriteString("mode: ")
	b.WriteString(mode)
	b.WriteByte('\n')
	for _, key := range order {
		blk := blocks[key]
		fmt.Fprintf(&b, "%s %s %d\n", key, blk.stmts, blk.count)
	}
	return os.WriteFile(dst, []byte(b.String()), 0o644) == nil
}

func exactCoverageFromProfile(profilePath string) string {
	out, err := command.Exec("go", "tool", "cover", fmt.Sprintf("-func=%s", profilePath)).CombinedOutput()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "total:") {
			parts := strings.Fields(line)
			if len(parts) > 0 {
				return strings.TrimSuffix(parts[len(parts)-1], "%")
			}
		}
	}
	return ""
}

func (g *Go) ensureToolInstalled(bin, pkg string) error {
	if _, err := command.RunInDir(g.rootDir, "which", bin); err == nil {
		return nil
	}

	_, err := command.RunInDir(g.rootDir, "go", "install", pkg)
	if err != nil {
		return fmt.Errorf("%s is not installed and go install failed: %w", bin, err)
	}
	return nil
}

func (g *Go) installWasmBrowserTest() error {
	return g.ensureToolInstalled("wasmbrowsertest", "webtyp.com/wasmbrowsertest@latest")
}

func (g *Go) installSitec() error {
	return g.ensureToolInstalled(sitecCommand, sitecInstallPath)
}

type wasmRun struct {
	output   string // combined go test output
	failed   bool
	timedOut []string // test names, or one "wasm tests exceeded Ns" entry
	coverage string   // calculateAverageCoverage(output), "0" if none
}

// runWasmIn runs the browser tests of dir: the packages in only when given, else every package that builds for wasm.
func (g *Go) runWasmIn(dir, coverPkg string, only []string, runAll bool, timeoutSec int) wasmRun {
	execArg := g.wasmExecArg()
	testArgs := []string{"test", "-exec", execArg, "-v", "-cover", "-coverpkg=" + coverPkg, "-count=1"}
	if len(only) > 0 {
		testArgs = append(testArgs, only...)
	} else {
		testArgs = append(testArgs, g.wasmTestPackages(dir, runAll)...)
	}

	wasmCtx, wasmCancel := context.WithTimeout(context.Background(), g.wasmTimeout(timeoutSec))
	defer wasmCancel()

	wasmCmd := GoTestCmdFn(wasmCtx, dir, "go", testArgs...)
	wasmCmd.Env = os.Environ()
	wasmCmd.Env = append(wasmCmd.Env, "GOOS=js", "GOARCH=wasm")

	var wasmOut bytes.Buffer
	wasmFilter := NewConsoleFilter(g.consoleOutput)
	wasmPipe := &paramWriter{
		write: func(p []byte) (n int, err error) {
			s := string(p)
			wasmOut.Write(p)
			wasmFilter.Add(s)
			return len(p), nil
		},
	}

	wasmCmd.Stdout = wasmPipe
	wasmCmd.Stderr = wasmPipe

	err := wasmCmd.Run()
	wasmFilter.Flush()

	wOutput := wasmOut.String()
	res := wasmRun{output: wOutput}

	if wasmCtx.Err() == context.DeadlineExceeded {
		res.failed = true
		if dir == g.rootDir {
			timedOut := FindTimedOutTests(wOutput)
			if len(timedOut) == 0 {
				timedOut = g.findWasmTimeoutCulprit(timeoutSec)
			}
			if len(timedOut) > 0 {
				for _, name := range timedOut {
					res.timedOut = append(res.timedOut, fmt.Sprintf("%s (exceeded %ds)", name, timeoutSec))
				}
			} else {
				res.timedOut = []string{fmt.Sprintf("wasm tests exceeded %ds", timeoutSec)}
			}
		} else {
			rel, _ := filepath.Rel(g.rootDir, dir)
			rel = filepath.ToSlash(rel)
			res.timedOut = []string{fmt.Sprintf("wasm tests in %s exceeded %ds", rel, timeoutSec)}
		}
	} else if err != nil {
		res.failed = true
	} else {
		res.coverage = calculateAverageCoverage(wOutput)
	}

	return res
}

// wasmEnabledIn reports whether dir has test files that only exist in the
// js/wasm build — the same rule the root has always used.
func (g *Go) wasmEnabledIn(dir string, runAll bool) bool {
	nativeArgs := []string{"list", "-f", "{{.ImportPath}} {{.TestGoFiles}} {{.XTestGoFiles}}"}
	if runAll {
		nativeArgs = append(nativeArgs, "-tags=integration")
	}
	nativeArgs = append(nativeArgs, "./...")
	nativeCmd := exec.Command("go", nativeArgs...)
	nativeCmd.Dir = dir
	nativeOut, _ := nativeCmd.CombinedOutput()

	wasmArgs := []string{"list", "-f", "{{.ImportPath}} {{.TestGoFiles}} {{.XTestGoFiles}}"}
	if runAll {
		wasmArgs = append(wasmArgs, "-tags=integration")
	}
	wasmArgs = append(wasmArgs, "./...")
	wasmCmd := exec.Command("go", wasmArgs...)
	wasmCmd.Dir = dir
	wasmCmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")
	wasmOut, _ := wasmCmd.CombinedOutput()

	return ShouldEnableWasm(string(nativeOut), string(wasmOut))
}

// wasmTestPackages lists the packages whose tests can actually be built for js/wasm.
//
// It exists because `go test ./...` under GOOS=js is wrong for any repo with two build
// targets (host tooling + an edge binary). A package whose sources are all `//go:build
// !wasm` still gets compiled by `./...`, and fails with "build constraints exclude all
// Go files" — a red suite that reports nothing about the code. The same goes for any
// package importing one. Selecting the packages up front means the runner only builds
// what the wasm target actually contains.
//
// Falls back to "./..." if go list gives nothing, so the caller still sees a real error
// instead of an empty, silently-passing run.
func (g *Go) wasmTestPackages(dir string, runAll bool) []string {
	pkgs, _ := g.listWasmTestPackages(dir, runAll)
	if len(pkgs) == 0 {
		return []string{"./..."}
	}
	return pkgs
}

// listWasmTestPackages lists the packages of dir that have tests and build for wasm. listed is false
// when go list itself failed (a broken module): the caller then lets go test report the real error.
func (g *Go) listWasmTestPackages(dir string, runAll bool) (pkgs []string, listed bool) {
	args := []string{"list", "-e", "-f", `{{.ImportPath}} {{len .GoFiles}} {{len .TestGoFiles}} {{len .XTestGoFiles}} {{join .IgnoredGoFiles ","}}`}
	if tags := buildTagsArg(runAll); tags != "" {
		args = append(args, tags)
	}
	args = append(args, "./...")

	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")
	out, err := cmd.Output() // stderr carries the excluded packages: expected, not fatal
	return ParseWasmTestPackages(string(out)), err == nil
}

// ParseWasmTestPackages keeps the packages that have tests AND can be built for wasm.
//
// Columns: import path, len(GoFiles), len(TestGoFiles), len(XTestGoFiles), and the
// comma-joined IgnoredGoFiles (the column is absent when nothing was ignored).
func ParseWasmTestPackages(goListOut string) []string {
	var pkgs []string
	for _, line := range strings.Split(goListOut, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 4 && len(fields) != 5 {
			continue
		}
		path := fields[0]
		goFiles, err1 := strconv.Atoi(fields[1])
		testFiles, err2 := strconv.Atoi(fields[2])
		xTestFiles, err3 := strconv.Atoi(fields[3])
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}

		if testFiles == 0 && xTestFiles == 0 {
			continue // nothing to run here
		}
		// An internal test needs the package's own sources. When the wasm build
		// excluded every one of them, that is a host-only package, not a failure.
		// A package that never had sources — the tests/ directory, only _test.go
		// files — builds fine and is kept: its internal tests are its whole content.
		if testFiles > 0 && goFiles == 0 && len(fields) == 5 && hasIgnoredSource(fields[4]) {
			continue
		}
		pkgs = append(pkgs, path)
	}
	return pkgs
}

// hasIgnoredSource reports whether a comma-joined IgnoredGoFiles list names a
// non-test source file.
func hasIgnoredSource(ignored string) bool {
	for _, f := range strings.Split(ignored, ",") {
		if f != "" && !strings.HasSuffix(f, "_test.go") {
			return true
		}
	}
	return false
}

// ShouldEnableWasm decides if WASM tests should be run based on go list output differences
func ShouldEnableWasm(nativeOut, wasmOut string) bool {
	// fmt.Printf("DEBUG: ShouldEnableWasm check starting\n")
	nativeFiles := parseGoListFiles(nativeOut)
	// fmt.Printf("DEBUG: ShouldEnableWasm - Native files found: %d\n", len(nativeFiles))
	wasmFiles := parseGoListFiles(wasmOut)
	// fmt.Printf("DEBUG: ShouldEnableWasm - WASM files found: %d\n", len(wasmFiles))

	// Activation condition: at least one test file in WASM that is NOT in Native
	// This means it has a //go:build wasm tag or similar.
	for f := range wasmFiles {
		if !nativeFiles[f] {
			return true
		}
	}
	return false
}

// IsWasmOnlyModule reports whether a module whose stdlib `go test` ran nothing
// builds only for js/wasm. stdTestOutput is that `go test` output; wasmListOut is
// `GOOS=js GOARCH=wasm go list ./...` in the same directory. Every file excluded
// by build constraints means WASM-only; "matched no packages" means WASM-only only
// when js/wasm does list packages — a documentation-only module (no Go code at
// all) says "matched no packages" for both targets and has nothing to test.
func IsWasmOnlyModule(stdTestOutput, wasmListOut string) bool {
	if strings.Contains(stdTestOutput, msgBuildConstraintsExcludeAll) {
		return true
	}
	if !strings.Contains(stdTestOutput, msgMatchedNoPackages) {
		return false
	}
	for _, line := range strings.Split(wasmListOut, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.Contains(line, msgMatchedNoPackages) && !strings.HasPrefix(line, "go: ") {
			return true
		}
	}
	return false
}

const (
	msgMatchedNoPackages          = "matched no packages"
	msgBuildConstraintsExcludeAll = "build constraints exclude all Go files"
)

// wasmPackageList returns `GOOS=js GOARCH=wasm go list ./...` run in dir.
func (g *Go) wasmPackageList(dir string) string {
	cmd := exec.Command("go", "list", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")
	out, _ := cmd.CombinedOutput()
	return string(out)
}

// HasVFlag checks if -v is already present in the args
func HasVFlag(args []string) bool {
	for _, arg := range args {
		if arg == "-v" || arg == "-test.v" {
			return true
		}
	}
	return false
}

// parseGoListFiles converts the output of go list into a map of unique test files
func parseGoListFiles(output string) map[string]bool {
	fileMap := make(map[string]bool)
	lines := strings.Split(output, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// fmt.Printf("DEBUG: parse line: %q\n", line)
		// Legitimate go list lines for this template usually contain '['
		// but we must skip error messages that might start with "package" or involve "syscall/js"
		if !strings.Contains(line, "[") {
			continue
		}

		// Extract package path and file list: "path [a_test.go b_test.go] []"
		parts := strings.SplitN(line, " ", 2)
		if len(parts) < 2 {
			continue
		}
		pkgPath := parts[0]
		fileList := parts[1]

		// Final check: pkgPath shouldn't have spaces if it's a real path from go list
		if strings.Contains(pkgPath, " ") {
			continue
		}

		// Normalize file list and add to map: pkgPath/file
		fileList = strings.ReplaceAll(fileList, "[", "")
		fileList = strings.ReplaceAll(fileList, "]", "")
		files := strings.Fields(fileList)
		for _, f := range files {
			fileMap[pkgPath+"/"+f] = true
		}
	}
	// fmt.Printf("DEBUG: Found %d unique test files\n", len(fileMap))
	return fileMap
}

// EvaluateTestResults analyzes the output of go test and decides the outcome
// This function is pure and can be easily tested.
func EvaluateTestResults(err error, output, moduleName string, msgs []string, skipRace bool) (testStatus, raceStatus string, stdTestsRan bool, newMsgs []string) {
	testStatus = "Failed"
	raceStatus = "Detected"
	if skipRace {
		raceStatus = "Skipped"
	}

	newMsgs = msgs

	addMsg := func(ok bool, msg string) {
		symbol := "✅"
		if !ok {
			symbol = "❌"
		}
		newMsgs = append(newMsgs, fmt.Sprintf("%s %s", msg, symbol))
	}

	// Determine if any stdlib tests actually ran by looking for ok/FAIL markers in output
	// Use more robust matching that handles different spacing/tabs
	hasStdOk := strings.Contains(output, "ok  ") || strings.Contains(output, "ok\t") || strings.Contains(output, "\tok\t")
	hasStdFail := strings.Contains(output, "FAIL  ") || strings.Contains(output, "FAIL\t") || strings.Contains(output, "\tFAIL\t")
	stdTestsRan = hasStdOk || hasStdFail

	if err == nil {
		testStatus = "Passing"
		if !skipRace {
			raceStatus = "Clean"
			addMsg(true, "race")
		} else {
			addMsg(true, "race skipped")
		}
		addMsg(true, "tests")
		stdTestsRan = true
		return
	}

	// It failed (exit code != 0). Is it a real test failure or just build constraints?
	// Check for real test failures: "--- FAIL"
	// Also check for "FAIL\t" but EXCLUDE "[setup failed]" if we have valid tests passing elsewhere
	hasRealFailures := strings.Contains(output, "--- FAIL")

	if !hasRealFailures {
		// Look for FAIL lines that are NOT setup failures
		lines := strings.Split(output, "\n")
		for _, line := range lines {
			if (strings.Contains(line, "FAIL\t") || strings.Contains(line, "FAIL  ")) &&
				!strings.Contains(line, "[setup failed]") {
				hasRealFailures = true
				break
			}
		}
	}

	// Check for build failures: "[build failed]" or similar
	hasBuildFailures := strings.Contains(output, "[build failed]")

	// Check for exclusion errors (can be explicit or part of setup failed)
	isExclusionError := strings.Contains(output, "matched no packages") ||
		strings.Contains(output, "build constraints exclude all Go files")

	// Special case: Setup failed due to build constraints but other tests PASSED
	if !hasRealFailures && !hasBuildFailures {
		if strings.Contains(output, "[setup failed]") && isExclusionError && hasStdOk {
			// This is the "Partial Success" scenario (client)
			// Treat as success
		} else if strings.Contains(output, "[setup failed]") {
			// Setup failed for other reasons (and no other success confirmed logic override)
			hasRealFailures = true
		}
	}

	if !hasRealFailures && !hasBuildFailures && (isExclusionError || hasStdOk) {
		// It's a "Partial Success" or "Exclusion Only"
		testStatus = "Passing"
		if !skipRace {
			raceStatus = "Clean"
			if stdTestsRan {
				addMsg(true, "race")
			}
		} else {
			if stdTestsRan {
				addMsg(true, "race skipped")
			}
		}

		if stdTestsRan {
			addMsg(true, "tests")
		}
	} else {
		// Real failure
		addMsg(false, fmt.Sprintf("Test errors found in %s", moduleName))
	}

	return
}

// HasTimeoutFlag checks if -timeout is already present in the args
func HasTimeoutFlag(args []string) bool {
	for _, arg := range args {
		if arg == "-timeout" || strings.HasPrefix(arg, "-timeout=") ||
			arg == "-test.timeout" || strings.HasPrefix(arg, "-test.timeout=") {
			return true
		}
	}
	return false
}

// FindTimedOutTests parses go test output and extracts test names that timed out.
// Handles two scenarios:
// 1. Go's native timeout: "panic: test timed out after Ns\n  running tests:\n    TestName (Ns)"
// 2. Process killed externally (context.WithTimeout): finds the last "=== RUN" without a matching "--- PASS/FAIL"
func FindTimedOutTests(output string) []string {
	// Try Go's native timeout format: "running tests:" section
	if strings.Contains(output, "running tests:") {
		re := regexp.MustCompile(`(?m)^\s+(\S+)\s+\(\d+`)
		var names []string
		inRunning := false
		for _, line := range strings.Split(output, "\n") {
			if strings.Contains(line, "running tests:") {
				inRunning = true
				continue
			}
			if inRunning {
				if matches := re.FindStringSubmatch(line); len(matches) > 1 {
					names = append(names, matches[1])
				} else if strings.TrimSpace(line) != "" && !strings.HasPrefix(strings.TrimSpace(line), "goroutine") {
					continue
				} else {
					break
				}
			}
		}
		if len(names) > 0 {
			return names
		}
	}

	// Fallback: find the last "=== RUN" without a matching "--- PASS/FAIL"
	// Works when process is killed externally (context timeout, SIGKILL)
	var lastRun string
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "=== RUN") {
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				lastRun = fields[2]
			}
		}
		if strings.Contains(line, "--- PASS:") || strings.Contains(line, "--- FAIL:") || strings.Contains(line, "--- SKIP:") {
			lastRun = ""
		}
	}
	if lastRun != "" {
		return []string{lastRun}
	}

	return nil
}

// discoverWasmTestNames scans WASM test source files for func TestXxx declarations.
// Used as fallback when wasmbrowsertest doesn't relay === RUN lines before a timeout kill.
// findWasmTimeoutCulprit retries WASM tests individually to identify which test hangs.
// Called after a bulk WASM run times out (wasmbrowsertest buffers output, so we can't
// determine the culprit from the output buffer).
func (g *Go) findWasmTimeoutCulprit(timeoutSec int) []string {
	names := g.discoverWasmTestNames()
	if len(names) <= 1 {
		return names
	}

	g.log("Identifying timed out wasm test...")

	for _, name := range names {
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSec)*time.Second)
		cmd := GoTestCmdFn(ctx, g.rootDir, "go", "test", "-exec", "wasmbrowsertest", "-run", "^"+name+"$", "-v", "./...")
		cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")
		cmd.Stdout = nil
		cmd.Stderr = nil
		cmd.Run()
		timedOut := ctx.Err() == context.DeadlineExceeded
		cancel()
		if timedOut {
			return []string{name}
		}
	}
	return nil
}

func (g *Go) discoverWasmTestNames() []string {
	listCmd := exec.Command("go", "list", "-f",
		`{{range .TestGoFiles}}{{$.Dir}}/{{.}} {{end}}{{range .XTestGoFiles}}{{$.Dir}}/{{.}} {{end}}`,
		"./...")
	listCmd.Dir = g.rootDir
	listCmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")
	out, err := listCmd.Output()
	if err != nil {
		return nil
	}

	re := regexp.MustCompile(`func (Test\w+)\(`)
	var names []string
	seen := make(map[string]bool)
	for _, path := range strings.Fields(string(out)) {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, m := range re.FindAllStringSubmatch(string(data), -1) {
			if !seen[m[1]] {
				names = append(names, m[1])
				seen[m[1]] = true
			}
		}
	}
	return names
}
