// Command telegram-mcp is a single-binary Telegram MCP server.
//
//	telegram-mcp serve [--read-only] [--account name]
//	telegram-mcp login [--qr] [--phone +998...] [--account name]
//	telegram-mcp status [--account name]
//	telegram-mcp logout [--account name]
//	telegram-mcp install claude-desktop|claude-code [--name telegram] [--read-only] [--force]
//	telegram-mcp watch [--consumer default] [--account name]
//	telegram-mcp ack --consumer <name> --cursor <n> [--account name]
//	telegram-mcp download --chat <chat> --message <id> [...]
//	telegram-mcp send --chat <chat> --file <path> [...]
//	telegram-mcp version
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gotd/contrib/middleware/floodwait"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/telegram/updates/hook"
	"github.com/gotd/td/tg"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itskamol/telegram-mcp-go/internal/audit"
	"github.com/itskamol/telegram-mcp-go/internal/config"
	"github.com/itskamol/telegram-mcp-go/internal/dlclient"
	"github.com/itskamol/telegram-mcp-go/internal/feed"
	"github.com/itskamol/telegram-mcp-go/internal/fsguard"
	"github.com/itskamol/telegram-mcp-go/internal/hub"
	"github.com/itskamol/telegram-mcp-go/internal/install"
	"github.com/itskamol/telegram-mcp-go/internal/login"
	"github.com/itskamol/telegram-mcp-go/internal/mcpserver"
	"github.com/itskamol/telegram-mcp-go/internal/secret"
	"github.com/itskamol/telegram-mcp-go/internal/selfupdate"
	"github.com/itskamol/telegram-mcp-go/internal/storage"
	"github.com/itskamol/telegram-mcp-go/internal/tele"
)

// version is set by the release build: -ldflags "-X main.version=v1.2.3".
var version = "dev"

const usage = `telegram-mcp: Telegram MCP server in one binary

Usage:
  telegram-mcp serve  [--read-only] [--account name]   run the MCP server on stdio
  telegram-mcp login  [--qr] [--phone +998...] [--account name]
  telegram-mcp status [--account name]
  telegram-mcp logout [--account name]
  telegram-mcp install claude-desktop|claude-code [--name telegram] [--read-only] [--force]
  telegram-mcp watch  [--consumer default] [--account name]   wake an agent on new messages (below)
  telegram-mcp ack --consumer <name> --cursor <n> [--account name]
                     acknowledge the consumer's messages up to and including the cursor,
                     as get_new_messages with ack_cursor does, through the running server;
                     prints {"consumer":"<name>","cursor":<n>} (exit 1 if no server is
                     running, the consumer is unknown or the cursor is behind the stored one)
  telegram-mcp download --chat <chat> --message <id> [--dir d] [--file-name n] [--account name]
                     download a message's attachment through the running server; waits
                     until done, prints the path (exit 1 on failure)
  telegram-mcp send --chat <chat> --file <path> [--caption c] [--parse-mode m] [--as-document]
                    [--reply-to id] [--topic-id id] [--idempotency-key k] [--account name]
                     send a file through the running server; waits until it is sent,
                     prints the message id (exit 1 on failure)
  telegram-mcp update [--check] [--version v0.9.2]   replace this binary with a release
  telegram-mcp version

watch prints one JSON line per chat with new or edited messages, ids only:
  {"chat_id":-1004325193310,"first_id":1142,"last_id":1143,"count":2,"edits":1}
first_id and last_id are Telegram message ids, not get_new_messages
cursors; edits says how many of count are edits of earlier messages. watch never acknowledges anything: read with
get_new_messages for the same consumer and ack with its ack_cursor or with
telegram-mcp ack. Messages left unacknowledged for 5 minutes are announced
again. It runs until stopped (Ctrl-C, SIGTERM or
SIGALRM) or until its output is closed.

Settings live in ~/.config/telegram-mcp/config.toml (see "status").
The session is stored encrypted in SQLite; its key is kept in the OS keychain.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	// SIGALRM too: Go ignores it by default, and an alarm (perl -e 'alarm N;
	// exec ...') is how macOS scripts bound a command such as watch.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGALRM)
	defer stop()

	var err error
	switch cmd, args := os.Args[1], os.Args[2:]; cmd {
	case "serve":
		err = runServe(ctx, args)
	case "watch":
		err = runWatch(ctx, args)
	case "install":
		err = runInstall(ctx, args)
	case "login":
		err = runLogin(ctx, args)
	case "status":
		err = runStatus(ctx, args)
	case "logout":
		err = runLogout(ctx, args)
	case "update":
		err = runUpdate(ctx, args)
	case "download":
		err = runDownload(ctx, args)
	case "send":
		err = runSend(ctx, args)
	case "ack":
		err = runAck(ctx, args)
	case "version", "--version", "-v":
		fmt.Println(version)
	case "help", "--help", "-h":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// env is everything a command needs once flags are parsed.
type env struct {
	paths   config.Paths
	cfg     config.Config
	db      *storage.DB
	session *storage.Session
	account string
}

func (e *env) close() {
	if e.db != nil {
		_ = e.db.Close()
	}
}

// setup parses the shared --account flag, loads config and opens storage.
// needAPI is false for commands that can run without API credentials.
// When another process holds the profile it returns storage.ErrLocked
// together with an env that has paths, config and account but no database.
func setup(fs *flag.FlagSet, args []string, needAPI bool) (*env, error) {
	account := fs.String("account", config.DefaultAccount, "account label, for several Telegram accounts")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if err := config.ValidateAccount(*account); err != nil {
		return nil, err
	}

	paths, err := config.ResolvePaths()
	if err != nil {
		return nil, err
	}
	moved, err := config.Migrate(config.LegacyDir(), paths)
	if err != nil {
		return nil, fmt.Errorf("move profile to the XDG layout: %w", err)
	}
	for _, m := range moved {
		fmt.Fprintf(os.Stderr, "moved to %s\n", m)
	}
	cfg, err := config.Load(paths)
	if err != nil {
		return nil, err
	}
	if needAPI {
		if err := cfg.Validate(paths); err != nil {
			return nil, err
		}
	}
	if err := paths.EnsureDirs(); err != nil {
		return nil, err
	}
	db, err := storage.Open(paths.DB)
	if errors.Is(err, storage.ErrLocked) {
		return &env{paths: paths, cfg: cfg, account: *account}, err
	}
	if err != nil {
		return nil, err
	}
	return &env{
		paths:   paths,
		cfg:     cfg,
		db:      db,
		session: storage.NewSession(db, secret.Keyring{}, *account),
		account: *account,
	}, nil
}

func (e *env) client(handler telegram.UpdateHandler, mw ...telegram.Middleware) *telegram.Client {
	return telegram.NewClient(e.cfg.APIID, e.cfg.APIHash, telegram.Options{
		SessionStorage: e.session,
		UpdateHandler:  handler,
		NoUpdates:      handler == nil,
		Middlewares:    mw,
		Device: telegram.DeviceConfig{
			DeviceModel: "telegram-mcp",
			AppVersion:  version,
		},
	})
}

func runServe(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	readOnly := fs.Bool("read-only", false, "register only the read tools (overrides config)")
	e, err := setup(fs, args, true)
	if errors.Is(err, storage.ErrLocked) {
		// Another serve owns the Telegram connection: share it.
		ro := *readOnly || e.cfg.ReadOnly
		return hub.Relay(ctx, hub.SocketPath(e.paths.DataDir, e.account, version, ro), os.Stdin, os.Stdout, 30*time.Second)
	}
	if err != nil {
		return err
	}
	defer e.close()

	ok, err := e.session.Exists(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("not logged in: run `telegram-mcp login` first")
	}

	auditLog, err := audit.Open(e.paths.Audit, e.account)
	if err != nil {
		return err
	}
	defer auditLog.Close()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	watch, err := e.cfg.Watch()
	if err != nil {
		return err
	}
	scope := feed.Scope{Chats: watch, All: e.cfg.WatchAll, Allowed: e.cfg.AllowedChatIDs}
	fw, err := newFeedWiring(ctx, e, scope, log)
	if err != nil {
		return err
	}

	// Flood waits up to a minute are slept through transparently; longer
	// ones fail the tool call instead of hanging past its timeout.
	waiter := floodwait.NewWaiter().WithMaxWait(time.Minute).WithMaxRetries(3)
	var c *telegram.Client
	if fw != nil {
		// Updates that come back as RPC results (our own sends, reads and
		// deletes) must reach the manager too, or its pts falls behind and
		// every next update looks like a gap.
		c = e.client(fw.gaps, waiter, hook.UpdateHook(fw.gaps.Handle), hook.AffectedHook(fw.gaps))
	} else {
		c = e.client(nil, waiter)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if fw != nil {
		go fw.stopOnFatal(cancel, e, log)
	}

	return waiter.Run(ctx, func(ctx context.Context) error {
		return c.Run(ctx, func(ctx context.Context) error {
			self, err := c.Self(ctx)
			if err != nil {
				return fmt.Errorf("session is not authorized (run `telegram-mcp login`): %w", err)
			}
			svc, err := tele.NewService(ctx, c.API(), storage.NewPeers(e.db, e.account), self)
			if err != nil {
				return err
			}
			svc.Pools, svc.Log = c, log // files on other DCs download from there
			policy := mcpserver.Policy{
				ReadOnly:       e.cfg.ReadOnly,
				AllowedChatIDs: e.cfg.AllowedChatIDs,
				MaxDelete:      e.cfg.MaxDelete,
				AllowedRoots:   e.cfg.AllowedRoots,
				MaxDownload:    int64(e.cfg.MaxDownloadMB) << 20,
				MaxUpload:      int64(e.cfg.MaxUploadMB) << 20,
			}
			var feedTool *mcpserver.Feed
			if fw != nil {
				feedTool = &mcpserver.Feed{Store: fw.store, Notify: fw.handler.Notify, Scope: scope}
			}
			// One download registry for both servers, on the client's context:
			// a read-only and a full session must not fetch one file twice.
			downloads := mcpserver.NewDownloads(ctx)
			downloads.Log = log
			downloads.Journal = sweepPartials(ctx, e, log)
			full := mcpserver.New(svc, policy, auditLog, version, feedTool, downloads)
			policy.ReadOnly = true
			readOnlySrv := mcpserver.New(svc, policy, auditLog, version, feedTool, downloads)

			// Serve other processes of this profile on two sockets, one per
			// mode, so a --read-only relay can only reach read tools.
			ctx, cancel := context.WithCancel(ctx)
			var wg sync.WaitGroup
			defer func() {
				cancel()  // stops the listeners, relayed sessions and updates...
				wg.Wait() // ...and waits for them, in this order
				// Then the downloads, which write audit lines and need the
				// pools, and then the pools.
				downloads.Shutdown()
				if err := svc.Close(); err != nil {
					log.Warn("close download pools", "err", err)
				}
			}()
			for ro, srv := range map[bool]*mcp.Server{false: full, true: readOnlySrv} {
				ln, err := hub.Listen(hub.SocketPath(e.paths.DataDir, e.account, version, ro))
				if err != nil {
					return fmt.Errorf("listen for other processes: %w", err)
				}
				wg.Go(func() { hub.Serve(ctx, ln, srv, log) })
			}
			if fw != nil {
				fw.handler.Service = svc // before updates start flowing
				wg.Go(func() { fw.run(ctx, c.API(), self.ID, e.cfg.FeedRetentionDays, log) })
			}

			own := full
			if *readOnly {
				own = readOnlySrv
			}
			fmt.Fprintf(os.Stderr, "telegram-mcp %s serving %s on stdio\n", version, describe(self))
			return own.Run(ctx, &mcp.StdioTransport{})
		})
	})
}

// feedWiring is what watching chats adds to serve: gotd's updates manager
// feeding the buffer.
type feedWiring struct {
	store   *feed.Store
	handler *feed.Handler
	gaps    *updates.Manager
}

// newFeedWiring returns nil when no chat is watched; serve then runs
// without Telegram updates, as before.
func newFeedWiring(ctx context.Context, e *env, scope feed.Scope, log *slog.Logger) (*feedWiring, error) {
	if !scope.Enabled() {
		return nil, nil
	}
	store, err := feed.NewStore(ctx, e.db, e.account)
	if err != nil {
		return nil, err
	}
	state, err := feed.NewState(ctx, e.db, storage.NewPeers(e.db, e.account), e.account)
	if err != nil {
		return nil, err
	}
	h := feed.NewHandler(store, feed.NewNotifier(), scope, log)
	d := tg.NewUpdateDispatcher()
	h.Register(d)
	gaps := updates.New(updates.Config{Handler: d, Storage: state, AccessHasher: state, UserAccessHasher: state})
	return &feedWiring{store: store, handler: h, gaps: gaps}, nil
}

// run receives updates until ctx ends and prunes the buffer hourly.
func (f *feedWiring) run(ctx context.Context, api *tg.Client, selfID int64, retentionDays int, log *slog.Logger) {
	go func() {
		retention := time.Duration(retentionDays) * 24 * time.Hour
		for t := time.NewTicker(time.Hour); ; {
			if n, err := f.store.Prune(ctx, time.Now().Add(-retention)); err != nil && ctx.Err() == nil {
				log.Error("prune feed", "err", err)
			} else if n > 0 {
				log.Info("pruned feed", "messages", n)
			}
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				return
			}
		}
	}()
	if err := f.gaps.Run(ctx, api, selfID, updates.AuthOptions{}); err != nil && ctx.Err() == nil {
		log.Error("telegram updates stopped", "err", err)
	}
}

// stopOnFatal ends the process when buffering fails beyond recovery. The
// failing handler is blocked, so the pts of its update is never saved and
// Telegram redelivers it after restart. Closing the database first lets
// SQLite checkpoint; committed data is safe in the WAL either way.
func (f *feedWiring) stopOnFatal(cancel context.CancelFunc, e *env, log *slog.Logger) {
	err := <-f.handler.Fatal
	log.Error("stopping: telegram updates cannot be buffered", "err", err)
	cancel()
	e.close()
	os.Exit(1)
}

func runLogin(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	useQR := fs.Bool("qr", false, "log in by scanning a QR code instead of entering a code")
	phone := fs.String("phone", "", "phone number in international format (asked if empty)")
	e, err := setup(fs, args, true)
	if err != nil {
		return err
	}
	defer e.close()

	dispatcher := tg.NewUpdateDispatcher()
	loggedIn := qrlogin.OnLoginToken(dispatcher)
	c := e.client(dispatcher)
	p := login.NewPrompter()

	return c.Run(ctx, func(ctx context.Context) error {
		if *useQR {
			err = login.QR(ctx, c, p, loggedIn)
		} else {
			err = login.Phone(ctx, c, p, *phone)
		}
		if err != nil {
			return fmt.Errorf("login: %w", err)
		}
		me, err := c.Self(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Logged in as %s (account %q).\n", describe(me), e.account)
		return nil
	})
}

func runStatus(ctx context.Context, args []string) error {
	e, err := setup(flag.NewFlagSet("status", flag.ContinueOnError), args, false)
	locked := errors.Is(err, storage.ErrLocked)
	if err != nil && !locked {
		return err
	}
	defer e.close()

	fmt.Printf("config:   %s\ndata:     %s\naudit:    %s\naccount:  %s\n",
		e.paths.Config, e.paths.DB, e.paths.Audit, e.account)
	if locked {
		// Connecting now would open a second connection on the same auth key.
		fmt.Println("session:  in use by a running telegram-mcp server (e.g. in Claude Desktop); not checked")
		return nil
	}
	ok, err := e.session.Exists(ctx)
	if err != nil {
		return err
	}
	if !ok {
		fmt.Println("session:  none (run `telegram-mcp login`)")
		return nil
	}
	if err := e.cfg.Validate(e.paths); err != nil {
		return err
	}

	c := e.client(nil)
	return c.Run(ctx, func(ctx context.Context) error {
		st, err := c.Auth().Status(ctx)
		if err != nil {
			return err
		}
		if !st.Authorized {
			fmt.Println("session:  stored but not authorized (run `telegram-mcp login`)")
			return nil
		}
		fmt.Printf("session:  authorized as %s\n", describe(st.User))
		return nil
	})
}

func runLogout(ctx context.Context, args []string) error {
	e, err := setup(flag.NewFlagSet("logout", flag.ContinueOnError), args, false)
	if err != nil {
		return err
	}
	defer e.close()

	ok, err := e.session.Exists(ctx)
	if err != nil {
		return err
	}
	if !ok {
		fmt.Fprintln(os.Stderr, "Not logged in.")
		return e.session.Delete(ctx) // drop a stray keychain key, if any
	}

	// Revoke on Telegram's side first, so a copied database is useless.
	// A local wipe still happens if that fails (offline, key already gone).
	var remoteErr error
	if e.cfg.Validate(e.paths) == nil {
		c := e.client(nil)
		remoteErr = c.Run(ctx, func(ctx context.Context) error {
			_, err := c.API().AuthLogOut(ctx)
			return err
		})
	} else {
		remoteErr = errors.New("api_id/api_hash not configured")
	}

	if err := e.session.Delete(ctx); err != nil {
		return err
	}
	if remoteErr != nil {
		fmt.Fprintf(os.Stderr, "Local session deleted, but Telegram was not told (%v).\n"+
			"End it manually in Telegram > Settings > Devices.\n", remoteErr)
		return nil
	}
	fmt.Fprintln(os.Stderr, "Logged out and local session deleted.")
	return nil
}

func describe(u *tg.User) string {
	if u == nil {
		return "unknown user"
	}
	name := u.FirstName
	if u.LastName != "" {
		name += " " + u.LastName
	}
	if u.Username != "" {
		name += " @" + u.Username
	}
	return fmt.Sprintf("%s (id %d)", name, u.ID)
}

func runInstall(ctx context.Context, args []string) error {
	if len(args) == 0 || (args[0] != "claude-desktop" && args[0] != "claude-code") {
		return errors.New("usage: telegram-mcp install claude-desktop|claude-code [--name telegram] [--read-only] [--force] [--account name]")
	}
	target := args[0]
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	name := fs.String("name", "telegram", "MCP server name in the client")
	readOnly := fs.Bool("read-only", false, "serve only the read tools")
	force := fs.Bool("force", false, "replace an existing entry with the same name")
	account := fs.String("account", config.DefaultAccount, "account label")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if err := config.ValidateAccount(*account); err != nil {
		return err
	}
	exe, err := install.Executable()
	if err != nil {
		return err
	}
	serveArgs := []string{"serve"}
	if *readOnly {
		serveArgs = append(serveArgs, "--read-only")
	}
	if *account != config.DefaultAccount {
		serveArgs = append(serveArgs, "--account", *account)
	}

	if target == "claude-code" {
		cmdArgs := append([]string{"mcp", "add", "--scope", "user", *name, "--", exe}, serveArgs...)
		claude, err := exec.LookPath("claude")
		if err != nil {
			fmt.Fprintf(os.Stderr, "claude CLI not found on PATH. Run this yourself:\n  claude %s\n", strings.Join(cmdArgs, " "))
			return nil
		}
		cmd := exec.CommandContext(ctx, claude, cmdArgs...)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		return cmd.Run()
	}

	path, err := install.DesktopConfigPath()
	if err != nil {
		return err
	}
	changed, err := install.AddToDesktopConfig(path, *name, install.Server{Command: exe, Args: serveArgs}, *force)
	if errors.Is(err, install.ErrExists) {
		return fmt.Errorf("%q is already in %s with other settings; pick another --name or pass --force", *name, path)
	}
	if err != nil {
		return err
	}
	if !changed {
		fmt.Fprintf(os.Stderr, "Already installed as %q in %s.\n", *name, path)
		return nil
	}
	fmt.Fprintf(os.Stderr, "Added %q to %s (previous version kept as .bak).\nRestart Claude Desktop to load it.\n", *name, path)
	return nil
}

// runWatch prints a line whenever watched chats get new messages, for an
// agent to wake on (Claude Code's Monitor tool notifies per output line).
// It reads the database next to the running server without its lock and
// never acknowledges: the agent reads and acks through get_new_messages.
func runWatch(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	account := fs.String("account", config.DefaultAccount, "account label")
	consumer := fs.String("consumer", "default", "get_new_messages consumer whose acknowledgements end re-announcements")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := config.ValidateAccount(*account); err != nil {
		return err
	}
	paths, err := config.ResolvePaths()
	if err != nil {
		return err
	}
	w := &feed.Watcher{
		Path: paths.DB, Account: *account, Consumer: *consumer,
		Every: 500 * time.Millisecond, Stale: 5 * time.Minute, Out: os.Stdout,
		Log: slog.New(slog.NewTextHandler(os.Stderr, nil)),
	}
	return w.Run(ctx)
}

// sweepPartials removes the temp files of downloads a killed server left
// behind, and returns the journal that records the next ones. It runs in
// the primary before any download starts.
func sweepPartials(ctx context.Context, e *env, log *slog.Logger) *storage.Partials {
	partials := storage.NewPartials(e.db, e.account)
	paths, err := partials.Take(ctx)
	if err != nil {
		log.Warn("read partial downloads", "err", err)
		return partials
	}
	if removed := fsguard.SweepParts(e.cfg.AllowedRoots, paths); len(removed) > 0 {
		log.Info("removed partial downloads of a previous run", "files", len(removed))
	}
	return partials
}

// releases is where update looks for releases; install.sh uses the same.
const releases = "https://github.com/itskamol/telegram-mcp"

// runUpdate replaces this binary with the latest release, or the one
// --version names, checked against the release's checksums.txt. A
// Homebrew install is left to brew. Running servers keep the old binary
// until their client restarts them.
func runUpdate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	check := fs.Bool("check", false, "only report whether a newer release exists")
	want := fs.String("version", "", "install this release (e.g. v0.9.1) instead of the latest; also downgrades")
	if err := fs.Parse(args); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return fmt.Errorf("find this binary: %w", err)
	}
	src := selfupdate.Source{Repo: releases, HTTP: &http.Client{Timeout: 5 * time.Minute},
		OS: runtime.GOOS, Arch: runtime.GOARCH}

	target := *want
	if target == "" {
		latest, err := src.Latest(ctx)
		if err != nil {
			return err
		}
		newer, err := selfupdate.Newer(version, latest)
		if err != nil {
			return fmt.Errorf("%w; pass --version %s to install that release", err, latest)
		}
		if !newer {
			fmt.Printf("telegram-mcp %s is up to date (latest release %s)\n", version, latest)
			return nil
		}
		target = latest
	} else if !strings.HasPrefix(target, "v") {
		target = "v" + target
	}

	if selfupdate.Brew(exe) {
		msg := fmt.Sprintf("telegram-mcp %s was installed by Homebrew; update it with: brew upgrade --cask telegram-mcp", version)
		if *check {
			fmt.Printf("%s is available. %s\n", target, msg)
			return nil
		}
		return errors.New(msg)
	}
	if *check {
		fmt.Printf("telegram-mcp %s: %s is available; run: telegram-mcp update\n", version, target)
		return nil
	}

	fmt.Printf("Downloading telegram-mcp %s for %s/%s...\n", target, runtime.GOOS, runtime.GOARCH)
	bin, err := src.Fetch(ctx, target)
	if err != nil {
		return err
	}
	if err := selfupdate.Replace(exe, bin); err != nil {
		return err
	}
	fmt.Printf("Updated %s: %s -> %s\n", exe, version, target)
	fmt.Println("Restart the MCP clients that use it (Claude Desktop, Claude Code sessions) and any " +
		"`telegram-mcp watch`, so they run the new version: a new relay does not talk to an old server.")
	return nil
}

// runDownload downloads a message's attachment through the running
// server, like the download_media tool, and waits until it is done: an
// agent can run it in the background and be told when it exits, instead
// of polling the file. It opens no Telegram connection (one per profile)
// and uses the read-only socket, which serves download_media and nothing
// that changes Telegram.
func runDownload(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("download", flag.ContinueOnError)
	account := fs.String("account", config.DefaultAccount, "account label")
	chat := fs.String("chat", "", "chat id, @username or me (required)")
	msg := fs.Int("message", 0, "id of the message with the attachment (required)")
	dir := fs.String("dir", "", "directory inside allowed_roots; default the first one")
	name := fs.String("file-name", "", "file name; default the original name")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *chat == "" || *msg <= 0 {
		return errors.New("usage: telegram-mcp download --chat <chat> --message <id> [--dir d] [--file-name n]")
	}
	if err := config.ValidateAccount(*account); err != nil {
		return err
	}
	paths, err := config.ResolvePaths()
	if err != nil {
		return err
	}
	cs, err := hub.Connect(ctx, hub.SocketPath(paths.DataDir, *account, version, true), 5*time.Second)
	if err != nil {
		return err
	}
	defer cs.Close()

	call := map[string]any{"chat": *chat, "message_id": *msg}
	if *dir != "" {
		call["dir"] = *dir
	}
	if *name != "" {
		call["file_name"] = *name
	}
	path, err := dlclient.Run(ctx, cs, call, os.Stderr)
	if errors.Is(err, context.Canceled) {
		return errors.New("stopped waiting; the download goes on in the server, run the same command again to wait for it")
	}
	if err != nil {
		return err
	}
	fmt.Println(path)
	return nil
}

// runSend sends a file through the running server, like the send_file
// tool, and waits until it is sent, printing the message id. It uses the
// full socket: send_file is a write, absent under read_only, so the
// command cannot get around it. It adds no idempotency key of its own, so
// a re-run with the same arguments, or the command send_file's "next"
// gives, joins the same upload instead of sending again.
func runSend(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	account := fs.String("account", config.DefaultAccount, "account label")
	chat := fs.String("chat", "", "chat id, @username or me (required)")
	file := fs.String("file", "", "file inside allowed_roots (required); a relative path that exists here is taken from here")
	caption := fs.String("caption", "", "caption")
	parseMode := fs.String("parse-mode", "", "plain (default), markdown or html, for the caption")
	asDocument := fs.Bool("as-document", false, "send images as files instead of compressed photos")
	replyTo := fs.Int("reply-to", 0, "id of a message in this chat to reply to")
	topicID := fs.Int("topic-id", 0, "forum topic id")
	key := fs.String("idempotency-key", "", "a key; the same key never sends twice")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *chat == "" || *file == "" {
		return errors.New("usage: telegram-mcp send --chat <chat> --file <path> [--caption c] [--as-document] [--idempotency-key k]")
	}
	if err := config.ValidateAccount(*account); err != nil {
		return err
	}
	// The server resolves a relative path inside its first allowed root;
	// someone at a shell means the file next to them, when there is one.
	path := *file
	if !filepath.IsAbs(path) {
		if _, err := os.Stat(path); err == nil {
			if path, err = filepath.Abs(path); err != nil {
				return err
			}
		}
	}
	paths, err := config.ResolvePaths()
	if err != nil {
		return err
	}
	cs, err := hub.Connect(ctx, hub.SocketPath(paths.DataDir, *account, version, false), 5*time.Second)
	if err != nil {
		return err
	}
	defer cs.Close()

	call := map[string]any{"chat": *chat, "path": path}
	for k, v := range map[string]string{"caption": *caption, "parse_mode": *parseMode, "idempotency_key": *key} {
		if v != "" {
			call[k] = v
		}
	}
	if *asDocument {
		call["as_document"] = true
	}
	if *replyTo != 0 {
		call["reply_to"] = *replyTo
	}
	if *topicID != 0 {
		call["topic_id"] = *topicID
	}
	id, err := dlclient.Send(ctx, cs, call, os.Stderr)
	if errors.Is(err, context.Canceled) {
		return errors.New("stopped waiting; the upload goes on in the server, run the same command again to wait for it")
	}
	if err != nil {
		return err
	}
	fmt.Println(id)
	return nil
}

// runAck acknowledges a consumer's messages up to and including --cursor
// through the running server, as get_new_messages with ack_cursor does, and
// prints the stored position. A script that wakes on `watch` can read with
// get_new_messages, then ack and restart watch in one shell call. Unlike
// the tool it refuses an unknown consumer (the tool would create one) and
// a cursor behind the stored one (the tool ignores it): from a shell
// either is a typo. The same cursor again is fine. It uses the read-only
// socket: acknowledging changes nothing on Telegram.
func runAck(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("ack", flag.ContinueOnError)
	account := fs.String("account", config.DefaultAccount, "account label")
	consumer := fs.String("consumer", "", "get_new_messages consumer (required)")
	cursor := fs.Int64("cursor", 0, "cursor of a get_new_messages answer (required); acknowledges every message up to and including it")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *consumer == "" || *cursor <= 0 {
		return errors.New("usage: telegram-mcp ack --consumer <name> --cursor <n> [--account name]")
	}
	if err := config.ValidateAccount(*account); err != nil {
		return err
	}
	paths, err := config.ResolvePaths()
	if err != nil {
		return err
	}
	cs, err := hub.Connect(ctx, hub.SocketPath(paths.DataDir, *account, version, true), 5*time.Second)
	if err != nil {
		return err
	}
	defer cs.Close()

	stored, found, err := feed.Offset(ctx, paths.DB, *account, *consumer)
	if err != nil {
		return fmt.Errorf("read consumer %q: %w", *consumer, err)
	}
	if !found {
		return fmt.Errorf("unknown consumer %q: it has never read with get_new_messages", *consumer)
	}
	if *cursor < stored {
		return fmt.Errorf("cursor %d is behind consumer %q's acknowledged cursor %d; nothing changed", *cursor, *consumer, stored)
	}
	if err := dlclient.Ack(ctx, cs, *consumer, *cursor); err != nil {
		return err
	}
	if stored, _, err = feed.Offset(ctx, paths.DB, *account, *consumer); err != nil {
		return fmt.Errorf("read consumer %q after the ack: %w", *consumer, err)
	}
	out, err := json.Marshal(struct {
		Consumer string `json:"consumer"`
		Cursor   int64  `json:"cursor"`
	}{*consumer, stored})
	if err != nil {
		return err
	}
	fmt.Println(string(out))
	return nil
}
