package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// ErrClosed indicates the underlying JSON-RPC stream has closed.
var ErrClosed = errors.New("acp: connection closed")

const maxFrameBytes = 32 * 1024 * 1024 // 32 MiB max single NDJSON message

type wireEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RequestHandler services a reverse JSON-RPC request sent by the ACP server.
type RequestHandler func(ctx context.Context, rawID string, method string, params json.RawMessage) (any, error)

// NotificationHandler receives a one-way JSON-RPC notification from the server.
type NotificationHandler func(method string, params json.RawMessage)

type notifItem struct {
	env   wireEnvelope
	flush chan struct{}
}

// Conn multiplexes bidirectional JSON-RPC 2.0 requests, responses, and
// notifications over newline-delimited JSON streams.
type Conn struct {
	r       io.Reader
	w       io.WriteCloser
	onReq   RequestHandler
	onNotif NotificationHandler
	onEOF   func() error

	ctx    context.Context
	cancel context.CancelFunc

	writeMu sync.Mutex
	nextID  atomic.Int64

	mu       sync.Mutex
	pending  map[string]chan wireEnvelope
	closed   bool
	closeErr error

	notifMu       sync.RWMutex
	notifClosed   bool
	notifStopping chan struct{}
	notifCh       chan notifItem
	notifDone     chan struct{}
	readDone      chan struct{}
	closeOnce     sync.Once
}

// NewConn starts reading and dispatching JSON-RPC 2.0 frames over r and w.
func NewConn(parent context.Context, r io.Reader, w io.WriteCloser, onReq RequestHandler, onNotif NotificationHandler) *Conn {
	ctx, cancel := context.WithCancel(parent)
	c := &Conn{
		r:             r,
		w:             w,
		onReq:         onReq,
		onNotif:       onNotif,
		ctx:           ctx,
		cancel:        cancel,
		pending:       make(map[string]chan wireEnvelope),
		notifStopping: make(chan struct{}),
		notifCh:       make(chan notifItem, 256),
		notifDone:     make(chan struct{}),
		readDone:      make(chan struct{}),
	}
	go c.dispatchNotifications()
	go c.readLoop()
	return c
}

// setOnEOF installs an optional hook invoked when readLoop hits io.EOF so
// subprocess transports can surface the real process exit / stderr error
// instead of racing with ErrClosed.
func (c *Conn) setOnEOF(fn func() error) {
	c.mu.Lock()
	c.onEOF = fn
	c.mu.Unlock()
}

func (c *Conn) getOnEOF() func() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.onEOF
}

// Done closes when the connection terminates.
func (c *Conn) Done() <-chan struct{} {
	return c.readDone
}

// Err returns the reason the connection closed, or nil while open.
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeErr
}

// Close shuts down the transport and wakes all pending callers.
func (c *Conn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		c.failWithError(ErrClosed)
		c.cancel()
		err = c.w.Close()
	})
	return err
}

// Call sends a JSON-RPC 2.0 request and decodes the response into out (if non-nil).
func (c *Conn) Call(ctx context.Context, method string, params any, out any) error {
	idNum := c.nextID.Add(1)
	idKey := strconv.FormatInt(idNum, 10)
	ch := make(chan wireEnvelope, 1)

	c.mu.Lock()
	if c.closed {
		err := c.closeErr
		c.mu.Unlock()
		return fmt.Errorf("%s: %w", method, err)
	}
	c.pending[idKey] = ch
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.pending, idKey)
		c.mu.Unlock()
	}()

	req := struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int64  `json:"id"`
		Method  string `json:"method"`
		Params  any    `json:"params,omitempty"`
	}{
		JSONRPC: "2.0",
		ID:      idNum,
		Method:  method,
		Params:  params,
	}
	if err := c.writeJSON(req); err != nil {
		return fmt.Errorf("write %s request: %w", method, err)
	}

	select {
	case resp, ok := <-ch:
		if !ok {
			return fmt.Errorf("%s: %w", method, c.Err())
		}
		if resp.Error != nil {
			return fmt.Errorf("%s: %w", method, resp.Error)
		}
		if out != nil && len(resp.Result) > 0 && string(resp.Result) != "null" {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("decode %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%s: %w", method, ctx.Err())
	case <-c.readDone:
		// Drain if the response arrived right before EOF.
		select {
		case resp, ok := <-ch:
			if ok {
				if resp.Error != nil {
					return fmt.Errorf("%s: %w", method, resp.Error)
				}
				if out != nil && len(resp.Result) > 0 && string(resp.Result) != "null" {
					if err := json.Unmarshal(resp.Result, out); err != nil {
						return fmt.Errorf("decode %s result: %w", method, err)
					}
				}
				return nil
			}
		default:
		}
		return fmt.Errorf("%s: %w", method, c.Err())
	}
}

// Notify sends a one-way JSON-RPC 2.0 notification without expecting a reply.
func (c *Conn) Notify(method string, params any) error {
	msg := struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
		Params  any    `json:"params,omitempty"`
	}{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}
	if err := c.writeJSON(msg); err != nil {
		return fmt.Errorf("notify %s: %w", method, err)
	}
	return nil
}

func (c *Conn) writeJSON(v any) error {
	c.mu.Lock()
	if c.closed {
		err := c.closeErr
		c.mu.Unlock()
		if err == nil {
			err = ErrClosed
		}
		return err
	}
	c.mu.Unlock()

	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.w.Write(data)
	return err
}

// FlushNotifications waits until all notifications queued before this call have
// been delivered by the notification dispatcher goroutine.
func (c *Conn) FlushNotifications(ctx context.Context) {
	c.notifMu.RLock()
	if c.notifClosed {
		c.notifMu.RUnlock()
		return
	}
	done := make(chan struct{})
	select {
	case c.notifCh <- notifItem{flush: done}:
		c.notifMu.RUnlock()
	case <-c.notifStopping:
		c.notifMu.RUnlock()
		return
	case <-c.readDone:
		c.notifMu.RUnlock()
		return
	case <-c.notifDone:
		c.notifMu.RUnlock()
		return
	case <-ctx.Done():
		c.notifMu.RUnlock()
		return
	}
	select {
	case <-done:
	case <-c.notifDone:
	case <-ctx.Done():
	}
}

func (c *Conn) dispatchNotifications() {
	defer close(c.notifDone)
	for item := range c.notifCh {
		if item.flush != nil {
			close(item.flush)
			continue
		}
		if c.onNotif != nil {
			c.onNotif(item.env.Method, item.env.Params)
		}
	}
}

func (c *Conn) readLoop() {
	defer func() {
		close(c.notifStopping)
		c.notifMu.Lock()
		c.notifClosed = true
		close(c.notifCh)
		c.notifMu.Unlock()
		<-c.notifDone
		close(c.readDone)
	}()

	reader := bufio.NewReaderSize(c.r, 64*1024)
	for {
		line, err := readLineBounded(reader, maxFrameBytes)
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				c.handleFrame(trimmed)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, os.ErrClosed) {
				eofErr := ErrClosed
				if onEOF := c.getOnEOF(); errors.Is(err, io.EOF) && onEOF != nil && !c.isClosed() {
					if resolved := onEOF(); resolved != nil {
						eofErr = resolved
					}
				}
				c.failWithError(eofErr)
			} else {
				c.failWithError(fmt.Errorf("acp read stream: %w", err))
			}
			c.cancel()
			return
		}
	}
}

func (c *Conn) handleFrame(raw []byte) {
	var env wireEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return
	}
	hasID := len(env.ID) > 0 && string(env.ID) != "null"

	switch {
	case hasID && env.Method == "":
		// Response to a client Call.
		key := normalizeIDKey(env.ID)
		c.mu.Lock()
		if ch := c.pending[key]; ch != nil {
			delete(c.pending, key)
			select {
			case ch <- env:
			default:
			}
		}
		c.mu.Unlock()

	case !hasID && env.Method != "":
		// Server-to-client notification (preserve strict ordering; fall back to
		// blocking send so no streaming token chunk is ever dropped).
		select {
		case c.notifCh <- notifItem{env: env}:
		case <-c.ctx.Done():
		}

	case hasID && env.Method != "":
		// Reverse server-to-client request (e.g. session/request_permission).
		// Preserve exact raw JSON ID ("1" vs 1) on the response!
		rawID := append(json.RawMessage(nil), env.ID...)
		idStr := normalizeIDKey(rawID)
		go c.handleServerRequest(rawID, idStr, env.Method, env.Params)
	}
}

func (c *Conn) handleServerRequest(rawID json.RawMessage, idStr string, method string, params json.RawMessage) {
	if c.onReq == nil {
		_ = c.writeJSON(struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Error   *RPCError       `json:"error"`
		}{
			JSONRPC: "2.0",
			ID:      rawID,
			Error:   &RPCError{Code: -32601, Message: "method not supported: " + method},
		})
		return
	}
	res, err := c.onReq(c.ctx, idStr, method, params)
	if err != nil {
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) {
			rpcErr = &RPCError{Code: -32000, Message: err.Error()}
		}
		_ = c.writeJSON(struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Error   *RPCError       `json:"error"`
		}{
			JSONRPC: "2.0",
			ID:      rawID,
			Error:   rpcErr,
		})
		return
	}
	if res == nil {
		res = map[string]any{}
	}
	_ = c.writeJSON(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  any             `json:"result"`
	}{
		JSONRPC: "2.0",
		ID:      rawID,
		Result:  res,
	})
}

func (c *Conn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *Conn) failWithError(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.closeErr = err
	pending := c.pending
	c.pending = make(map[string]chan wireEnvelope)
	c.mu.Unlock()

	for _, ch := range pending {
		close(ch)
	}
}

func normalizeIDKey(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	var unquoted string
	if json.Unmarshal(raw, &unquoted) == nil {
		return unquoted
	}
	return s
}

func readLineBounded(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		frag, isPrefix, err := r.ReadLine()
		buf = append(buf, frag...)
		if len(buf) > limit {
			return nil, fmt.Errorf("frame exceeds %d bytes", limit)
		}
		if !isPrefix || err != nil {
			return buf, err
		}
	}
}
