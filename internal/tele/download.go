package tele

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/pool"
	"github.com/gotd/td/rpc"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

const (
	// DownloadPartSize is the largest part upload.getFile serves.
	DownloadPartSize = 1 << 20
	// downloadConcurrency is the number of parts requested at once. A DC
	// pool connection carries one request at a time, so pools have exactly
	// this many connections.
	downloadConcurrency = 8
)

// Pools opens connections to other DCs and to the home DC, and reports
// the home DC; *telegram.Client satisfies it.
type Pools interface {
	DC(ctx context.Context, dc int, max int64) (telegram.CloseInvoker, error)
	Pool(max int64) (telegram.CloseInvoker, error)
	Config() tg.Config
}

// PartSink is where DownloadFile writes; Reset empties it for a restart.
type PartSink interface {
	io.WriterAt
	Reset() error
}

// DownloadFile writes f to w in parallel on f's DC. refetch reloads the
// message when the file reference expired.
//
// File references expire. On FILE_REFERENCE_EXPIRED the message is fetched
// again and, if it still holds the same file, the download restarts once
// from the start (Parallel cannot resume at an offset). Any error from
// w.Reset ends the download: it means a write of the first attempt is still
// running, which is a bug, not something to wait out.
func (s *Service) DownloadFile(ctx context.Context, f MediaFile, w PartSink,
	refetch func(context.Context) (MediaFile, error)) error {
	start := time.Now()
	err := s.download(ctx, f, w, refetch)
	if s.Log != nil {
		// For the measurement plan; nothing about the file or the chat.
		elapsed := time.Since(start).Round(time.Millisecond)
		if err == nil {
			s.Log.Info("download done", "dc", f.DC, "concurrency", downloadConcurrency,
				"bytes", f.Info.Size, "elapsed", elapsed)
		} else {
			var written int64 = -1 // unknown
			if c, ok := w.(interface{ Written() int64 }); ok {
				written = c.Written()
			}
			s.Log.Warn("download failed", "dc", f.DC, "concurrency", downloadConcurrency,
				"bytes", f.Info.Size, "written", written, "elapsed", elapsed, "err", err)
		}
	}
	return err
}

func (s *Service) download(ctx context.Context, f MediaFile, w PartSink,
	refetch func(context.Context) (MediaFile, error)) error {
	err := s.downloadOnce(ctx, f, w)
	if !tgerr.Is(err, "FILE_REFERENCE_EXPIRED") {
		return err
	}
	now, ferr := refetch(ctx)
	if ferr != nil {
		return fmt.Errorf("fetch the message again after its file reference expired: %w", ferr)
	}
	if !sameFile(f, now) {
		return ErrFileChanged
	}
	if err := w.Reset(); err != nil {
		return err
	}
	return s.downloadOnce(ctx, now, w)
}

// sameFile reports whether b is the file a was: same kind, id, thumbnail
// and size. Only the file reference may differ.
func sameFile(a, b MediaFile) bool {
	if a.Info.Size != b.Info.Size {
		return false
	}
	switch la := a.Location.(type) {
	case *tg.InputDocumentFileLocation:
		lb, ok := b.Location.(*tg.InputDocumentFileLocation)
		return ok && la.ID == lb.ID && la.ThumbSize == lb.ThumbSize
	case *tg.InputPhotoFileLocation:
		lb, ok := b.Location.(*tg.InputPhotoFileLocation)
		return ok && la.ID == lb.ID && la.ThumbSize == lb.ThumbSize
	}
	return false
}

func (s *Service) downloadOnce(ctx context.Context, f MediaFile, w io.WriterAt) error {
	api, err := s.fileAPI(ctx, f.DC)
	if err != nil {
		return err
	}
	_, err = downloader.NewDownloader().WithPartSize(DownloadPartSize).
		Download(api, f.Location).WithThreads(downloadConcurrency).Parallel(ctx, w)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	return nil
}

// homeDC is the account's DC, 0 while it is not known yet.
func (s *Service) homeDC() int {
	if s.Pools == nil {
		return 0
	}
	return s.Pools.Config().ThisDC
}

// poolOpenTimeout bounds one pool opening (dial and auth transfer).
const poolOpenTimeout = 30 * time.Second

var errServiceClosed = errors.New("service closed")

// dcCache holds the pools opened to other DCs, one per DC.
//
// An opening runs in its own goroutine, on a context of its own, never the
// caller's: a caller that gives up only stops waiting, and the opening
// still serves everyone else waiting for that DC. No lock is held while a
// DC is being opened, so a slow handshake holds up only its own DC.
type dcCache struct {
	base context.Context // parent of every opening; the client's run context

	mu      sync.Mutex
	entries map[int]*dcEntry
	closed  bool
	cancel  context.CancelFunc // cancels every opening; set with ctx
	ctx     context.Context
	openers sync.WaitGroup
}

// dcEntry is one DC's pool, or its opening while done is open.
type dcEntry struct {
	done chan struct{}
	pool telegram.CloseInvoker // set when done closes, unless err is
	err  error
}

// fileAPI returns the client to fetch a file stored on dc, always through
// a pool of downloadConcurrency connections to that DC:
//   - another DC: through the primary connection every part would first be
//     refused with FILE_MIGRATE;
//   - the home DC: Telegram limits the speed of each connection, so one
//     connection is measured at 1.4-2.4x slower than a pool. The pool uses
//     the primary key with sessions of its own, as official apps do; if it
//     cannot be opened, the primary connection is used for this download.
//
// While the home DC is unknown (0), or the file's DC is, the primary
// connection is used.
func (s *Service) fileAPI(ctx context.Context, dc int) (*tg.Client, error) {
	primary := tg.NewClient(floodLimit{s.API.Invoker()})
	if s.Pools == nil || dc == 0 {
		return primary, nil
	}
	home := s.Pools.Config().ThisDC
	if home == 0 {
		return primary, nil
	}

	c := &s.dcs
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errServiceClosed
	}
	e, ok := c.entries[dc]
	if !ok {
		if c.ctx == nil {
			c.ctx, c.cancel = context.WithCancel(cmp.Or(c.base, context.Background()))
		}
		if c.entries == nil {
			c.entries = map[int]*dcEntry{}
		}
		e = &dcEntry{done: make(chan struct{})}
		c.entries[dc] = e
		c.openers.Add(1)
		go s.openDC(dc, dc == home, e)
	}
	c.mu.Unlock()

	select {
	case <-e.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if e.err != nil {
		if dc == home && !errors.Is(e.err, errServiceClosed) {
			return primary, nil // slower, but the download still works
		}
		return nil, e.err
	}
	return tg.NewClient(floodLimit{e.pool}), nil
}

// openDC opens dc's pool for e: Pool for the home DC, which needs no auth
// transfer, DC for any other. A failure is not cached: the entry is
// dropped, so the next download tries again. A pool that arrives after
// Close is closed here, since Close has already collected the others.
func (s *Service) openDC(dc int, home bool, e *dcEntry) {
	c := &s.dcs
	defer c.openers.Done()
	defer close(e.done) // after the fields below are set, on every path

	ctx, cancel := context.WithTimeout(c.ctx, poolOpenTimeout)
	defer cancel()
	var pool telegram.CloseInvoker
	var err error
	if home {
		pool, err = s.Pools.Pool(downloadConcurrency)
	} else {
		pool, err = s.Pools.DC(ctx, dc, downloadConcurrency)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case err != nil:
		e.err = fmt.Errorf("connect to DC %d: %w", dc, err)
		delete(c.entries, dc)
	case c.closed:
		e.err = errors.Join(errServiceClosed, pool.Close())
	default:
		e.pool = pool
	}
}

// Close cancels the openings still running, waits for them, and closes
// every pool. Nothing opens after it.
func (s *Service) Close() error {
	c := &s.dcs
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	if c.cancel != nil {
		c.cancel()
	}
	c.mu.Unlock()

	// No opener starts once closed is set, so Wait cannot miss one.
	c.openers.Wait()

	c.mu.Lock()
	entries := c.entries
	c.entries = nil
	c.mu.Unlock()
	var errs []error
	for _, e := range entries {
		if e.pool != nil {
			errs = append(errs, e.pool.Close())
		}
	}
	return errors.Join(errs...)
}

// maxFloodSleep is the longest flood wait a download sleeps through, the
// same limit as the client's flood waiter.
const maxFloodSleep = time.Minute

// FloodError is a flood wait too long to sleep through inside a download.
// It is deliberately not a tgerr.Error, so gotd's downloader, which sleeps
// through any FLOOD_WAIT it sees, gives up instead.
type FloodError struct{ Seconds int }

func (e *FloodError) Error() string { return fmt.Sprintf("flood wait of %d seconds", e.Seconds) }

// floodLimit passes flood waits up to maxFloodSleep on to the downloader,
// which sleeps and retries them, and turns longer ones into a FloodError.
// It wraps both the pools, which bypass the client's middleware, and the
// home connection, whose waiter returns long waits as the original error.
//
// It also retries a part whose connection was lost (connLost): gotd gives
// those up, since a request the server acknowledged may have run, but
// upload.getFile only reads and upload.saveFilePart/saveBigFilePart store
// the same part again, so asking again is safe. Without this, one broken
// connection out of the pool fails a transfer of gigabytes.
type floodLimit struct{ next tg.Invoker }

// maxConnRetries is how many times one part is asked again after its
// connection was lost; connRetryDelay is the wait before the first retry,
// doubled for each next one.
const maxConnRetries = 5

var connRetryDelay = time.Second

func (f floodLimit) Invoke(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
	err := f.next.Invoke(ctx, in, out)
	delay := connRetryDelay
	for range maxConnRetries {
		if !connLost(ctx, err) {
			break
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(delay):
		}
		delay *= 2
		err = f.next.Invoke(ctx, in, out)
	}
	if d, ok := tgerr.AsFloodWait(err); ok && d > maxFloodSleep {
		return &FloodError{Seconds: int(d / time.Second)}
	}
	return err
}

// connLost reports whether err means the connection broke under the
// request, not that the request failed: no acknowledgement after gotd's
// resends, or the connection closed while the answer was awaited (seen as
// a cancellation the caller did not make).
func connLost(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	var limit *rpc.RetryLimitReachedErr
	return errors.As(err, &limit) || errors.Is(err, rpc.ErrEngineClosed) ||
		errors.Is(err, pool.ErrConnDead) || errors.Is(err, context.Canceled)
}

// ErrFileChanged means the message's file is no longer the one whose
// download started.
var ErrFileChanged = errors.New("the message's file changed during the download; call again")
