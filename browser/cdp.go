// Package browser drives a managed Chromium instance over the Chrome DevTools
// Protocol (CDP): launching it headless with its own profile, reading pages as
// a compact accessibility tree with stable element refs, performing clicks and
// typing, and streaming the page as JPEG frames for the desktop panel.
//
// It is a PoC: one managed browser per process, one "current" page plus tabs,
// no permissions, no persistence beyond the Chrome profile directory.
package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const (
	cdpCallTimeout             = 30 * time.Second
	cdpWriteTimeout            = 10 * time.Second
	cdpScreencastAckTimeout    = 5 * time.Second
	cdpScreencastAckQueueSize  = 16
	minScreencastFrameInterval = 50 * time.Millisecond
)

type screencastAck struct {
	sessionID string
	frameID   int
}

// cdpMessage is one CDP wire message in either direction.
type cdpMessage struct {
	ID        int64           `json:"id,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *cdpError       `json:"error,omitempty"`
}

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data,omitempty"`
}

func (e *cdpError) Error() string {
	if e.Data != "" {
		return fmt.Sprintf("cdp error %d: %s (%s)", e.Code, e.Message, e.Data)
	}
	return fmt.Sprintf("cdp error %d: %s", e.Code, e.Message)
}

// cdpConn is one browser-level websocket connection. Commands are correlated
// by id; events (messages carrying a method) are handed to onEvent on the read
// goroutine. onEvent must never block on a CDP call, or on a lock held across
// one, since the read goroutine is what delivers every response.
type cdpConn struct {
	ws      *websocket.Conn
	writeMu sync.Mutex
	nextID  atomic.Int64

	pendingMu sync.Mutex
	pending   map[int64]chan *cdpMessage

	done      chan struct{}
	closeOnce sync.Once
	closeErr  error

	ackCh   chan screencastAck
	onEvent func(sessionID, method string, params json.RawMessage)
}

func dialCDP(wsURL string, onEvent func(sessionID, method string, params json.RawMessage)) (*cdpConn, error) {
	return dialCDPContext(context.Background(), wsURL, 15*time.Second, onEvent)
}

func dialCDPContext(ctx context.Context, wsURL string, handshakeTimeout time.Duration, onEvent func(sessionID, method string, params json.RawMessage)) (*cdpConn, error) {
	d := *websocket.DefaultDialer
	if handshakeTimeout > 0 {
		d.HandshakeTimeout = handshakeTimeout
	}
	ws, _, err := d.DialContext(ctx, wsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("connect cdp: %w", err)
	}
	// Frames are already small; a large read limit keeps big AX trees from
	// tripping the default 32KB cap on websocket reads.
	ws.SetReadLimit(64 << 20)
	c := &cdpConn{
		ws:      ws,
		pending: make(map[int64]chan *cdpMessage),
		done:    make(chan struct{}),
		ackCh:   make(chan screencastAck, cdpScreencastAckQueueSize),
		onEvent: onEvent,
	}
	go c.readLoop()
	go c.ackLoop()
	return c, nil
}

// enqueueScreencastAck queues a Page.screencastFrameAck to be sent strictly in
// FIFO order at most once per minScreencastFrameInterval. Never blocks readLoop.
func (c *cdpConn) enqueueScreencastAck(sessionID string, frameID int) {
	ack := screencastAck{sessionID: sessionID, frameID: frameID}
	select {
	case c.ackCh <- ack:
	default:
		// Queue saturated: drop the oldest queued ack so the latest frameID
		// still gets acknowledged and Chrome does not stall waiting for an ack.
		select {
		case <-c.ackCh:
		default:
		}
		select {
		case c.ackCh <- ack:
		default:
		}
	}
}

func (c *cdpConn) ackLoop() {
	var nextAckAt time.Time
	for {
		select {
		case <-c.done:
			return
		case ack := <-c.ackCh:
			if wait := time.Until(nextAckAt); wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-timer.C:
				case <-c.done:
					timer.Stop()
					return
				}
			}
			actx, acancel := context.WithTimeout(context.Background(), cdpScreencastAckTimeout)
			_ = c.callContext(actx, ack.sessionID, "Page.screencastFrameAck", map[string]any{"sessionId": ack.frameID}, nil)
			acancel()
			nextAckAt = time.Now().Add(minScreencastFrameInterval)
		}
	}
}

func (c *cdpConn) readLoop() {
	defer c.close()
	for {
		_, data, err := c.ws.ReadMessage()
		if err != nil {
			return
		}
		var msg cdpMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		if msg.Method != "" {
			if c.onEvent != nil {
				c.onEvent(msg.SessionID, msg.Method, msg.Params)
			}
			continue
		}
		c.pendingMu.Lock()
		ch := c.pending[msg.ID]
		delete(c.pending, msg.ID)
		c.pendingMu.Unlock()
		if ch != nil {
			ch <- &msg
		}
	}
}

func (c *cdpConn) close() {
	c.closeOnce.Do(func() {
		c.closeErr = errors.New("cdp connection closed")
		close(c.done)
		_ = c.ws.Close()
	})
}

// call sends one CDP command and waits for its response. sessionID is empty
// for browser-level commands (Target.*), or the attached target's session for
// page-level ones. out may be nil; otherwise the result JSON is unmarshalled
// into it.
func (c *cdpConn) call(sessionID, method string, params any, out any) error {
	return c.callContext(context.Background(), sessionID, method, params, out)
}

func (c *cdpConn) callContext(ctx context.Context, sessionID, method string, params any, out any) error {
	id := c.nextID.Add(1)
	msg := map[string]any{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if sessionID != "" {
		msg["sessionId"] = sessionID
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return err
	}

	ch := make(chan *cdpMessage, 1)
	c.pendingMu.Lock()
	c.pending[id] = ch
	c.pendingMu.Unlock()

	c.writeMu.Lock()
	_ = c.ws.SetWriteDeadline(time.Now().Add(cdpWriteTimeout))
	err = c.ws.WriteMessage(websocket.TextMessage, payload)
	c.writeMu.Unlock()
	if err != nil {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		// gorilla/websocket caches the first write error permanently on Conn,
		// so close the connection immediately to trigger Manager's <-c.done
		// watchdog and allow subsequent operations to reconnect/relaunch.
		c.close()
		return fmt.Errorf("cdp write %s (connection closed): %w", method, err)
	}

	timer := time.NewTimer(cdpCallTimeout)
	defer timer.Stop()
	select {
	case resp := <-ch:
		if resp.Error != nil {
			return resp.Error
		}
		if out != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("cdp %s: decode result: %w", method, err)
			}
		}
		return nil
	case <-c.done:
		return fmt.Errorf("cdp %s: %w", method, c.closeErr)
	case <-timer.C:
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return fmt.Errorf("cdp %s: timed out", method)
	case <-ctx.Done():
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return ctx.Err()
	}
}
