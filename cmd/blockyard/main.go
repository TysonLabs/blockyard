// Command blockyard is the Blockyard server and its host-side tools.
//
//	blockyard serve   [-addr :8080] [-data ./data] [-cookie-secure]
//	blockyard passwd  [-data ./data] <username>
//	blockyard version
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/TysonLabs/blockyard/internal/archive"
	"github.com/TysonLabs/blockyard/internal/auth"
	"github.com/TysonLabs/blockyard/internal/fabricmeta"
	"github.com/TysonLabs/blockyard/internal/modrinth"
	"github.com/TysonLabs/blockyard/internal/review"
	"github.com/TysonLabs/blockyard/internal/runtime"
	"github.com/TysonLabs/blockyard/internal/servers"
	"github.com/TysonLabs/blockyard/internal/store"
	"github.com/TysonLabs/blockyard/internal/vanilla"
	"github.com/TysonLabs/blockyard/internal/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `Blockyard: run Minecraft servers inside parent-set limits.

Usage:
  blockyard serve   [-addr :8080] [-data ./data] [-cookie-secure]
  blockyard passwd  [-data ./data] <username>
  blockyard version

Environment: BLOCKYARD_ADDR and BLOCKYARD_DATA set the defaults of -addr and -data.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:])
	case "passwd":
		err = passwd(os.Args[2:])
	case "version":
		fmt.Println(version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "blockyard:", err)
		os.Exit(1)
	}
}

// defaultDockerSocket is the Engine socket to use when none is named: the
// system socket when it exists, else Docker Desktop's per-user socket.
func defaultDockerSocket() string {
	const system = "/var/run/docker.sock"
	if _, err := os.Stat(system); err == nil {
		return system
	}
	if home, err := os.UserHomeDir(); err == nil {
		user := filepath.Join(home, ".docker", "run", "docker.sock")
		if _, err := os.Stat(user); err == nil {
			return user
		}
	}
	return system
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// openStore opens the database in dataDir, creating the directory for the
// owner only: it holds password hashes and, later, the chat archive.
func openStore(ctx context.Context, dataDir string) (*store.Store, error) {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	return store.Open(ctx, filepath.Join(abs, "blockyard.db"))
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", envOr("BLOCKYARD_ADDR", ":8080"), "address to listen on")
	dataDir := fs.String("data", envOr("BLOCKYARD_DATA", "./data"), "data directory")
	cookieSecure := fs.Bool("cookie-secure", false, "mark cookies Secure (set when served over HTTPS)")
	dockerSock := fs.String("docker", envOr("BLOCKYARD_DOCKER", defaultDockerSocket()), "path of the Docker Engine socket")
	fs.Parse(args)
	if fs.NArg() != 0 {
		return fmt.Errorf("serve takes no arguments, got %q", fs.Args())
	}

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := openStore(ctx, *dataDir)
	if err != nil {
		return err
	}
	defer st.Close()

	rt := runtime.NewDocker(*dockerSock)
	mgr, err := servers.New(ctx, st, rt, log)
	if err != nil {
		return err
	}
	defer mgr.Close()
	if !mgr.RuntimeUp(ctx) {
		// Not fatal: accounts and the audit log work without Docker, and
		// the pages say that Docker is not answering.
		log.Warn("docker is not answering; servers cannot start until it does", "socket", *dockerSock)
	}
	// The add-on library keeps its files next to the database.
	addonDir := filepath.Join(*dataDir, "addons")
	mgr.SetAddonDir(addonDir)

	// The chat archive reads each running server's log. The manager lets
	// it read the rest of a log before the container that holds it goes.
	arc := archive.New(st, rt, mgr.ContainerName, log)
	mgr.SetBeforeRemove(arc.Drain)
	arcCtx, arcStop := context.WithCancel(ctx)
	arcDone := make(chan struct{})
	go func() { arc.Run(arcCtx); close(arcDone) }()
	defer func() { arcStop(); <-arcDone }()

	// Make containers match the database: start what should run, stop what
	// should not.
	if err := mgr.Reconcile(ctx); err != nil {
		return fmt.Errorf("read servers: %w", err)
	}

	// Chat review: new chat goes to the parent's model every few minutes.
	reviewer := review.New(st, review.NewModel(), review.NewNtfy(), log)
	go reviewer.Run(ctx)

	srv, err := web.New(ctx, web.Config{
		CookieSecure: *cookieSecure, Version: version,
		Catalogue: modrinth.New(version), AddonDir: addonDir, PackDir: filepath.Join(*dataDir, "packs"),
		Loaders: fabricmeta.New(),
		Review:  reviewer,
		Games:   vanilla.New(filepath.Join(*dataDir, "vanilla")),
	}, st, mgr, arc, log)
	if err != nil {
		return err
	}
	// Reserve the portal's address before opening the public file listener.
	// A parent may have saved the portal's own port as the file port: while
	// Blockyard is running that is a harmless, reported bind failure, and a
	// restart must not let the file listener take the port from the portal.
	portalLn, err := listenPortalFirst(*addr, func(net.Listener) error { return srv.StartFiles(ctx) })
	if err != nil {
		return fmt.Errorf("open listeners: %w", err)
	}
	defer portalLn.Close()
	// The public file listener hands library packs to players' games. It
	// is a second listener with its own handler: the portal is not on it.
	defer srv.StopFiles()
	if code := srv.SetupCode(); code != "" {
		// Plain text, not a log record: a person reads this once on the host.
		fmt.Fprintf(os.Stderr, "\n  Blockyard has no account yet.\n  Open the portal, go to /setup and enter this setup code:\n\n      %s\n\n", code)
	}

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}

	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if n, err := st.PruneSessions(ctx); err != nil {
					log.Error("session prune failed", "error", err)
				} else if n > 0 {
					log.Info("sessions pruned", "count", n)
				}
			}
		}
	}()

	errc := make(chan error, 1)
	go func() { errc <- httpSrv.Serve(portalLn) }()
	log.Info("blockyard listening", "addr", *addr, "version", version)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("blockyard stopping")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// listenPortalFirst reserves the LAN portal address before starting any
// other listener. If after fails, no listener is left behind.
func listenPortalFirst(addr string, after func(net.Listener) error) (net.Listener, error) {
	return openPortalFirst(func() (net.Listener, error) { return net.Listen("tcp", addr) }, after)
}

func openPortalFirst(open func() (net.Listener, error), after func(net.Listener) error) (net.Listener, error) {
	ln, err := open()
	if err != nil {
		return nil, err
	}
	if err := after(ln); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// passwd sets an account's password from the host. It is the recovery path
// when a parent is locked out: whoever can run commands on the host already
// controls Blockyard.
func passwd(args []string) error {
	fs := flag.NewFlagSet("passwd", flag.ExitOnError)
	dataDir := fs.String("data", envOr("BLOCKYARD_DATA", "./data"), "data directory")
	fs.Parse(args)
	if fs.NArg() != 1 {
		return errors.New("usage: blockyard passwd [-data ./data] <username>")
	}
	ctx := context.Background()
	st, err := openStore(ctx, *dataDir)
	if err != nil {
		return err
	}
	defer st.Close()

	u, err := st.UserByUsername(ctx, fs.Arg(0))
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("no account named %q", fs.Arg(0))
	}
	if err != nil {
		return err
	}
	pw, err := readNewPassword()
	if err != nil {
		return err
	}
	hash, err := auth.HashPassword(pw)
	if err != nil {
		return err
	}
	if err := st.SetPassword(ctx, store.Actor{Name: "host command"}, u.ID, hash, nil); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Password changed for %s. Their sessions are ended.\n", u.Username)
	return nil
}

func readNewPassword() (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		// Piped input: one line.
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return "", errors.New("no password on standard input")
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	fmt.Fprint(os.Stderr, "New password: ")
	first, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	fmt.Fprint(os.Stderr, "New password again: ")
	second, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	if string(first) != string(second) {
		return "", errors.New("the two passwords do not match")
	}
	return string(first), nil
}
