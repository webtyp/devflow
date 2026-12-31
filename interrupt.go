package devflow

import (
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// A cascade that is cut while it rewrites a dependent's go.mod left that repository half updated (8 of them on
// 2026-12-31). What is being rewritten is held here, and an interrupt puts it back before the process ends.
var held struct {
	sync.Mutex
	next  int
	files map[int][]fileSnapshot
}

const interruptedExitCode = 130

// HoldModFiles remembers the files of dir as they are now; an interrupt restores them until release is called.
// release may be called more than once.
// Example: release, err := devflow.HoldModFiles(dir, []string{"go.mod", "go.sum"})
func HoldModFiles(dir string, files []string) (release func(), err error) {
	snapshot, err := snapshotFiles(dir, files)
	if err != nil {
		return nil, err
	}
	return holdSnapshot(snapshot), nil
}

func holdSnapshot(snapshot []fileSnapshot) (release func()) {
	held.Lock()
	defer held.Unlock()
	if held.files == nil {
		held.files = map[int][]fileSnapshot{}
	}
	held.next++
	id := held.next
	held.files[id] = snapshot
	return func() {
		held.Lock()
		defer held.Unlock()
		delete(held.files, id)
	}
}

// RestoreOnInterrupt puts every held file back when the process is told to stop (Ctrl-C, SIGTERM, a closed
// terminal) and then ends it. Nothing can be done against a SIGKILL. A gopush command calls it once.
// Example: devflow.RestoreOnInterrupt(say)
func RestoreOnInterrupt(say func(...any)) {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		sig := <-stop
		held.Lock() // never released: nothing may be held or let go while the files are put back
		for _, snapshot := range held.files {
			for _, f := range snapshot {
				if err := f.restore(); err != nil {
					say("could not restore", f.path, err)
				}
			}
		}
		say("interrupted by", sig.String()+":", "restored the go.mod files of", len(held.files), "module(s) being updated")
		os.Exit(interruptedExitCode)
	}()
}
