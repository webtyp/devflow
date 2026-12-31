package devflow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	gitmod "webtyp.com/git"
)

// One publication runs at a time per user: two cascades write the same go.mod files and test half-written versions.
// Whoever arrives while another publishes takes a ticket and waits. Every ticket is a file its process keeps locked,
// so a process that dies leaves the queue by itself and nothing has to stay running.
const (
	publishTurnEnv     = "WEBTYP_GOPUSH_TURN" // the PID that has the turn; its child processes do not queue behind it
	publishQueueDirEnv = "WEBTYP_GOPUSH_QUEUE_DIR"
	publishTicketExt   = ".ticket"
	publishQueuePoll   = 500 * time.Millisecond
	publishDoorPoll    = 10 * time.Millisecond
)

// WaitForPublishTurn waits, in order of arrival, until no other publication of this user is running. what names this
// one for those who wait behind it, and say tells the person who is ahead. release gives the turn to the next.
// Example: release, err := devflow.WaitForPublishTurn(ctx, "gopush in ~/app", say)
func WaitForPublishTurn(ctx context.Context, what string, say func(...any)) (release func(), err error) {
	holder := os.Getenv(publishTurnEnv)
	if holder != "" && holder != strconv.Itoa(os.Getpid()) {
		return func() {}, nil
	}

	dir, err := publishQueueDir()
	if err != nil {
		return nil, err
	}
	ticket, path, err := takePublishTicket(ctx, dir, what)
	if err != nil {
		return nil, err
	}
	leave := func() {
		_ = os.Remove(path)
		gotestFlockUnlock(ticket)
		_ = ticket.Close()
	}

	said := ""
	for {
		ahead, err := publicationsAhead(ctx, dir, filepath.Base(path))
		if err != nil {
			leave()
			return nil, err
		}
		if len(ahead) == 0 {
			break
		}
		msg := fmt.Sprintf("⏳ another publication is running: %s — %d ahead of you, waiting for your turn", ahead[0], len(ahead))
		if msg != said {
			say(msg)
			said = msg
		}
		select {
		case <-ctx.Done():
			leave()
			return nil, ctx.Err()
		case <-time.After(publishQueuePoll):
		}
	}
	if said != "" {
		say("▶ your turn")
	}

	_ = os.Setenv(publishTurnEnv, strconv.Itoa(os.Getpid()))
	return func() {
		_ = os.Unsetenv(publishTurnEnv)
		leave()
	}, nil
}

// QueuedPublisher is a Publisher that waits for its turn before each publication.
type QueuedPublisher struct {
	Publisher Publisher
	Say       func(...any)
}

// Publish waits for the turn, publishes and gives the turn away.
func (q QueuedPublisher) Publish(message, tag string, skipTests, skipRace, skipDependents, skipBackup, skipTag, skipVerify bool) (gitmod.PushResult, error) {
	dir, _ := os.Getwd()
	release, err := WaitForPublishTurn(context.Background(), dir+": "+message, q.Say)
	if err != nil {
		return gitmod.PushResult{}, err
	}
	defer release()
	return q.Publisher.Publish(message, tag, skipTests, skipRace, skipDependents, skipBackup, skipTag, skipVerify)
}

func publishQueueDir() (string, error) {
	dir := os.Getenv(publishQueueDirEnv)
	if dir == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return "", fmt.Errorf("publish queue: %w", err)
		}
		dir = filepath.Join(cache, "devflow", "publish_queue")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("publish queue: %w", err)
	}
	return dir, nil
}

// lockPublishDoor serializes taking and reading tickets, so a ticket is never seen before it is locked and numbers
// follow the order of arrival.
func lockPublishDoor(ctx context.Context, dir string) (unlock func(), err error) {
	f, err := os.OpenFile(filepath.Join(dir, "door.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("publish queue: %w", err)
	}
	for !gotestFlockTryExclusive(f) {
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(publishDoorPoll):
		}
	}
	return func() {
		gotestFlockUnlock(f)
		_ = f.Close()
	}, nil
}

func publishTickets(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("publish queue: %w", err)
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), publishTicketExt) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

func takePublishTicket(ctx context.Context, dir, what string) (*os.File, string, error) {
	unlock, err := lockPublishDoor(ctx, dir)
	if err != nil {
		return nil, "", err
	}
	defer unlock()

	names, err := publishTickets(dir)
	if err != nil {
		return nil, "", err
	}
	next := 1
	if len(names) > 0 {
		last, _ := strconv.Atoi(strings.TrimSuffix(names[len(names)-1], publishTicketExt))
		next = last + 1
	}
	path := filepath.Join(dir, fmt.Sprintf("%012d%s", next, publishTicketExt))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return nil, "", fmt.Errorf("publish queue: %w", err)
	}
	gotestFlockTryExclusive(f) // nobody else can hold it: the file is new and the door is ours
	line := strings.SplitN(what, "\n", 2)[0]
	if _, err := fmt.Fprintf(f, "%s (PID %d, since %s)", line, os.Getpid(), time.Now().Format("15:04")); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, "", fmt.Errorf("publish queue: %w", err)
	}
	return f, path, nil
}

// publicationsAhead describes the living tickets older than mine, the running one first, and removes the dead ones.
func publicationsAhead(ctx context.Context, dir, mine string) ([]string, error) {
	unlock, err := lockPublishDoor(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer unlock()

	names, err := publishTickets(dir)
	if err != nil {
		return nil, err
	}
	var ahead []string
	for _, name := range names {
		if name >= mine {
			break
		}
		path := filepath.Join(dir, name)
		f, err := os.OpenFile(path, os.O_RDWR, 0o600)
		if os.IsNotExist(err) {
			continue // it left meanwhile
		}
		if err != nil {
			return nil, fmt.Errorf("publish queue: %w", err)
		}
		if gotestFlockTryExclusive(f) {
			_ = os.Remove(path)
			gotestFlockUnlock(f)
		} else {
			what, _ := os.ReadFile(path)
			ahead = append(ahead, string(what))
		}
		_ = f.Close()
	}
	return ahead, nil
}
