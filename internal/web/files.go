package web

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TysonLabs/blockyard/internal/store"
)

// FileServer is the public file listener. It is the only part of
// Blockyard that the internet may reach, so it does one thing: it hands
// an approved library pack to whoever asks for it by its long random
// name. It has no pages, no sign-in, no forms and no cookies, and it
// shares no route with the portal.
type FileServer struct {
	store   *store.Store
	packDir string
	log     *slog.Logger
	// slots bounds the downloads that run at one time.
	slots chan struct{}

	mu   sync.Mutex
	srv  *http.Server
	port int
	err  error
}

// maxDownloads is how many pack downloads run at one time.
const maxDownloads = 16

// downloadTime is the longest one download may take.
const downloadTime = 30 * time.Minute

func newFileServer(st *store.Store, packDir string, log *slog.Logger) *FileServer {
	return &FileServer{store: st, packDir: packDir, log: log, slots: make(chan struct{}, maxDownloads)}
}

// Handler is everything the listener answers.
func (f *FileServer) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
		h.Set("Referrer-Policy", "no-referrer")
		notFound := func() { http.Error(w, "not found", http.StatusNotFound) }
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// A join page: /j/<32 hex>, its modpack file and its stylesheet.
		if rest, ok := strings.CutPrefix(r.URL.Path, "/j/"); ok {
			f.serveJoin(w, r, rest)
			return
		}
		// A pack: /p/<32 hex>.zip. Nothing else exists here.
		name, ok := strings.CutPrefix(r.URL.Path, "/p/")
		id, isZip := strings.CutSuffix(name, ".zip")
		if !ok || !isZip {
			notFound()
			return
		}
		p, err := f.store.PackByPublicID(r.Context(), id)
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				// Not "there is no such pack": say "try again", so a game
				// does not take a database hiccup for a missing pack.
				f.log.Error("public pack read failed", "error", err)
				h.Set("Retry-After", "30")
				http.Error(w, "try again", http.StatusServiceUnavailable)
				return
			}
			notFound()
			return
		}
		if !store.ValidPackSum(p.SHA256) {
			notFound()
			return
		}
		select {
		case f.slots <- struct{}{}:
			defer func() { <-f.slots }()
		default:
			h.Set("Retry-After", "30")
			http.Error(w, "busy, try again", http.StatusServiceUnavailable)
			return
		}
		file, err := os.Open(filepath.Join(f.packDir, p.SHA256+".zip"))
		if err != nil {
			f.log.Error("public pack file open failed", "pack_id", p.ID, "error", err)
			notFound()
			return
		}
		defer file.Close()
		if fi, err := file.Stat(); err != nil || fi.Size() != p.Size {
			f.log.Error("public pack file is not the stored size", "pack_id", p.ID)
			notFound()
			return
		}
		// The listener has no write timeout: a pack can be large and a
		// player's line slow. Each download gets its own limit instead.
		http.NewResponseController(w).SetWriteDeadline(time.Now().Add(downloadTime))
		h.Set("Content-Type", "application/zip")
		// Approval controls whether this public URL exists. Do not let an
		// intermediary keep serving it after a parent retires the pack.
		h.Set("Cache-Control", "no-store")
		http.ServeContent(w, r, "", time.UnixMilli(p.CreatedAt), file)
	})
}

// Apply makes the listener match the setting: port 0 stops it, another
// port moves it. It returns why the port could not be opened, if so.
func (f *FileServer) Apply(port int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if port == f.port && f.err == nil {
		return nil
	}
	if f.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := f.srv.Shutdown(ctx); err != nil {
			f.srv.Close()
		}
		cancel()
		f.srv = nil
	}
	f.port, f.err = port, nil
	if port == 0 {
		return nil
	}
	ln, err := net.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		f.err = err
		f.log.Error("file listener could not open its port", "port", port, "error", err)
		return err
	}
	srv := &http.Server{
		Handler:           f.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
	f.srv = srv
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			f.log.Error("file listener stopped", "error", err)
		}
	}()
	f.log.Info("file listener open", "port", port)
	return nil
}

// State is the port the listener should be on (0 = off) and the error
// that keeps it from listening there, if any.
func (f *FileServer) State() (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.port, f.err
}

// Close stops the listener.
func (f *FileServer) Close() { f.Apply(0) }
