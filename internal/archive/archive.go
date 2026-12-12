// Package archive copies what players say on each server into the chat
// archive.
//
// One follower per running server reads the container's log as it is
// written and stores the events with the position it has read to. The
// position is in the database, so a restart of Blockyard continues where
// it stopped, and reading a stretch twice stores it once.
//
// A container's log disappears with the container. The server manager
// therefore calls Drain after it stops a container and before it removes
// it.
package archive

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/TysonLabs/blockyard/internal/chatlog"
	"github.com/TysonLabs/blockyard/internal/runtime"
	"github.com/TysonLabs/blockyard/internal/store"
)

const (
	// syncEvery is how often the list of running servers is checked.
	syncEvery = 5 * time.Second
	// retryAfter is the pause before a follower connects again.
	retryAfter = 3 * time.Second
	// cursorEvery is how often the read position is stored while the log
	// has no player events. An event is always stored at once.
	cursorEvery  = 2 * time.Second
	drainTimeout = 30 * time.Second
)

// Archiver follows the logs of the running servers.
type Archiver struct {
	store *store.Store
	rt    runtime.Runtime
	name  func(serverID int64) string
	log   *slog.Logger

	// Short pauses for tests.
	syncEvery, retryAfter time.Duration

	wg sync.WaitGroup
	mu sync.Mutex
	// followers holds the servers that have a follower, and whether it is
	// connected to the log right now.
	followers map[int64]bool
}

// New builds an archiver. name gives the container name of a server.
func New(st *store.Store, rt runtime.Runtime, name func(int64) string, log *slog.Logger) *Archiver {
	return &Archiver{store: st, rt: rt, name: name, log: log, syncEvery: syncEvery, retryAfter: retryAfter, followers: map[int64]bool{}}
}

// Run follows the running servers until ctx ends, then waits for the
// followers to store what they hold.
func (a *Archiver) Run(ctx context.Context) {
	defer a.wg.Wait()
	for {
		a.sync(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(a.syncEvery):
		}
	}
}

// sync starts a follower for each server that should run and has none.
func (a *Archiver) sync(ctx context.Context) {
	list, err := a.store.ListServers(ctx, false)
	if err != nil {
		if ctx.Err() == nil {
			a.log.Error("chat archive: server list failed", "error", err)
		}
		return
	}
	for _, sv := range list {
		if sv.Desired != store.DesiredRunning {
			continue
		}
		a.mu.Lock()
		_, has := a.followers[sv.ID]
		if !has {
			a.followers[sv.ID] = false
			a.wg.Add(1)
			go a.follow(ctx, sv.ID)
		}
		a.mu.Unlock()
	}
}

// Connected reports whether the server's log is being read right now.
func (a *Archiver) Connected(serverID int64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.followers[serverID]
}

func (a *Archiver) setConnected(id int64, on bool) {
	a.mu.Lock()
	if _, has := a.followers[id]; has {
		a.followers[id] = on
	}
	a.mu.Unlock()
}

// follow reads one server's log for as long as the server should run.
func (a *Archiver) follow(ctx context.Context, id int64) {
	defer a.wg.Done()
	defer func() {
		a.mu.Lock()
		delete(a.followers, id)
		a.mu.Unlock()
	}()
	for {
		err := a.read(ctx, id, true)
		a.setConnected(id, false)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			a.log.Warn("chat archive: log read stopped", "server_id", id, "error", err)
		}
		// The stream ended: the container stopped, was replaced, or the
		// runtime went away. Go on only while the server should run.
		sv, serr := a.store.ServerByID(ctx, id)
		if serr == nil && (sv.Deleted() || sv.Desired != store.DesiredRunning) {
			return
		}
		if errors.Is(serr, store.ErrNotFound) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(a.retryAfter):
		}
	}
}

// Drain stores what is left in a server's log. The server manager calls it
// after it stopped the container and before it removes it. An error means
// lines may be unread: the caller must keep the container.
func (a *Archiver) Drain(ctx context.Context, id int64) error {
	ctx, cancel := context.WithTimeout(ctx, drainTimeout)
	defer cancel()
	return a.read(ctx, id, false)
}

// read stores the log from the stored position on. With follow it returns
// when the stream ends.
func (a *Archiver) read(ctx context.Context, id int64, follow bool) error {
	cursor, err := a.store.ChatCursor(ctx, id)
	if err != nil {
		return err
	}
	var (
		rows      []store.ChatRow
		last      = cursor
		stored    = cursor
		lastStore = time.Now()
	)
	// flush stores the events held and the position. It uses its own
	// context so that a shutdown still stores what was read.
	flush := func() error {
		if len(rows) == 0 && last == stored {
			return nil
		}
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if _, err := a.store.AppendChat(fctx, id, rows, last); err != nil {
			return err
		}
		rows, stored, lastStore = rows[:0], last, time.Now()
		return nil
	}
	since := time.Time{}
	if cursor > 0 {
		since = time.Unix(0, cursor)
	}
	err = a.rt.LogsSince(ctx, a.name(id), since, follow, func(l runtime.LogLine) error {
		if follow {
			a.setConnected(id, true)
		}
		ns := l.At.UnixNano()
		if ns > last {
			last = ns
		}
		ev, ok := chatlog.Parse(cleanLine(l.Text))
		if ok {
			rows = append(rows, store.ChatRow{AtNs: ns, Event: ev})
		}
		// While following, an event is stored at once. A drain stores in
		// batches: nothing else can remove the container meanwhile.
		if (ok && follow) || len(rows) >= 200 || time.Since(lastStore) >= cursorEvery {
			return flush()
		}
		return nil
	})
	if ferr := flush(); ferr != nil && err == nil {
		err = ferr
	}
	if errors.Is(err, context.Canceled) && follow {
		return nil
	}
	return err
}

// cleanLine removes the colour codes a console line can carry, so that the
// parser sees the text.
func cleanLine(s string) string {
	if !containsEsc(s) {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
				j++
			}
			i = j
			continue
		}
		out = append(out, s[i])
	}
	return string(out)
}

func containsEsc(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b {
			return true
		}
	}
	return false
}
