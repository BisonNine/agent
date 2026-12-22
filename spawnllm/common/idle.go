/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package common

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// --- Idle timeout for streamed calls ---

// IdleTimeoutError reports a call that received no data from the server for
// Limit: no response headers, or no further bytes of the body. It matches
// context.DeadlineExceeded (errors.Is), so it is classified and handled as
// the timeout it is.
type IdleTimeoutError struct {
	Limit time.Duration
}

func (e *IdleTimeoutError) Error() string {
	return "no data from the model for " + durationText(e.Limit)
}

// Is reports a match for context.DeadlineExceeded.
func (e *IdleTimeoutError) Is(target error) bool { return target == context.DeadlineExceeded }

// Timeout reports true, as a net.Error timeout does.
func (e *IdleTimeoutError) Timeout() bool { return true }

// durationText is "1 second" or "N seconds" for whole seconds, else the
// duration as Go writes it.
func durationText(d time.Duration) string {
	if d%time.Second != 0 {
		return d.String()
	}
	if n := int64(d / time.Second); n != 1 {
		return fmt.Sprintf("%d seconds", n)
	}
	return "1 second"
}

// IdleWatch cancels a call that receives no data for its limit. A call
// starts it with WatchIdle before sending the request, calls Touch when the
// response headers arrive, reads the body through Body (each read that
// returns data touches it), and maps its error through Err. Stop releases it.
type IdleWatch struct {
	limit  time.Duration
	parent context.Context
	cancel context.CancelFunc
	timer  *time.Timer
	fired  atomic.Bool
}

// WatchIdle returns a context derived from ctx that is cancelled once limit
// passes without a Touch, and the watch that does it. A limit of 0 or less
// watches nothing: the context is ctx's and the watch never fires.
func WatchIdle(ctx context.Context, limit time.Duration) (context.Context, *IdleWatch) {
	cctx, cancel := context.WithCancel(ctx)
	w := &IdleWatch{limit: limit, parent: ctx, cancel: cancel}
	if limit > 0 {
		w.timer = time.AfterFunc(limit, func() {
			w.fired.Store(true)
			cancel()
		})
	}
	return cctx, w
}

// Touch records that data arrived and restarts the limit.
func (w *IdleWatch) Touch() {
	if w.timer != nil {
		w.timer.Reset(w.limit)
	}
}

// Stop releases the watch and cancels its context. Call it once the
// response has been read.
func (w *IdleWatch) Stop() {
	if w.timer != nil {
		w.timer.Stop()
	}
	w.cancel()
}

// Err returns err, or an *IdleTimeoutError in its place when the watch
// cancelled the call. A caller's own cancellation or deadline wins: err is
// then returned as it is.
func (w *IdleWatch) Err(err error) error {
	if err == nil || !w.fired.Load() || w.parent.Err() != nil {
		return err
	}
	return &IdleTimeoutError{Limit: w.limit}
}

// Body returns rc with every read that returns data touching the watch.
func (w *IdleWatch) Body(rc io.ReadCloser) io.ReadCloser {
	return &idleBody{ReadCloser: rc, w: w}
}

type idleBody struct {
	io.ReadCloser

	w *IdleWatch
}

func (b *idleBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.w.Touch()
	}
	return n, err
}

// IsEventStream reports whether resp, the 200 reply to a request that asked
// to stream, carries Server-Sent Events: its Content-Type is
// text/event-stream or, failing that, its body begins with an SSE field or
// comment. A reply that begins otherwise (a JSON object from an endpoint that
// ignores stream, an HTML page, an empty body) is not, and is read as a
// single reply. When the body has to be looked at, resp.Body is replaced by
// a reader that still returns every byte.
func IsEventStream(resp *http.Response) bool {
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		return true
	}
	if strings.Contains(ct, "json") || strings.Contains(ct, "html") {
		return false
	}
	br := bufio.NewReader(resp.Body)
	resp.Body = struct {
		io.Reader
		io.Closer
	}{br, resp.Body}
	for i := 1; ; i++ {
		b, err := br.Peek(i)
		if err != nil {
			return false // the body ended (or failed) before anything but space
		}
		switch c := b[i-1]; c {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			// An SSE line is a field name ("data:", "event:", ...) or a
			// comment (":").
			return c == ':' || (c >= 'a' && c <= 'z')
		}
	}
}
