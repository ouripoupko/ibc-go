package common

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"
)

// Request is an HTTP request to a partner's node.
type Request struct {
	Method string            `json:"method"`
	URL    string            `json:"url"`
	Params map[string]string `json:"params"`
	JSON   any               `json:"json"`
}

// Sender delivers a request.
type Sender interface {
	Send(ctx context.Context, req Request) ([]byte, error)
}

// HTTPSender sends requests over HTTP with a JSON body and returns the
// response body. A non-2xx status is an error.
type HTTPSender struct {
	Client *http.Client // nil means a client with a 30 second timeout
}

var defaultClient = &http.Client{Timeout: 30 * time.Second}

func (s *HTTPSender) Send(ctx context.Context, req Request) ([]byte, error) {
	u, err := url.Parse(req.URL)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	for k, v := range req.Params {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	body, err := json.Marshal(req.JSON)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.Method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	client := s.Client
	if client == nil {
		client = defaultClient
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return respBody, fmt.Errorf("%s %s: %s", req.Method, req.URL, resp.Status)
	}
	return respBody, nil
}

// RecordingSender keeps requests instead of sending them, for tests.
type RecordingSender struct {
	mu       sync.Mutex
	requests []Request
}

func (s *RecordingSender) Send(_ context.Context, req Request) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req)
	return nil, nil
}

// Requests returns the requests sent so far, in order.
func (s *RecordingSender) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// ErrOutboxClosed is returned when a request is queued after Close.
var ErrOutboxClosed = errors.New("outbox is closed")

// Outbox sends queued requests from goroutines of its own, one lane per
// recipient node. Each lane sends in order, one request at a time, so a node
// receives what was queued for it in order; lanes do not wait for each
// other, so a node that is slow or never answers delays only what is queued
// for it. A lane's goroutine ends when its queue is empty. The queues are
// unbounded, so Put never blocks. Failed sends are logged and dropped.
type Outbox struct {
	sender Sender
	mu     sync.Mutex
	lanes  map[string][]Request // queued requests, by recipient node
	closed bool
	wg     sync.WaitGroup
}

// NewOutbox returns an outbox that delivers through sender.
func NewOutbox(sender Sender) *Outbox {
	return &Outbox{sender: sender, lanes: map[string][]Request{}}
}

// Put queues a request.
func (o *Outbox) Put(req Request) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return ErrOutboxClosed
	}
	key := recipientNode(req.URL)
	queue, running := o.lanes[key]
	o.lanes[key] = append(queue, req)
	if !running {
		o.wg.Add(1)
		go o.run(key)
	}
	return nil
}

// Close stops the outbox after every queued request has been sent.
func (o *Outbox) Close() {
	o.mu.Lock()
	o.closed = true
	o.mu.Unlock()
	o.wg.Wait()
}

// run sends a lane's requests until its queue is empty.
func (o *Outbox) run(key string) {
	defer o.wg.Done()
	for {
		o.mu.Lock()
		queue := o.lanes[key]
		if len(queue) == 0 {
			delete(o.lanes, key)
			o.mu.Unlock()
			return
		}
		req := queue[0]
		queue[0] = Request{}
		o.lanes[key] = queue[1:]
		o.mu.Unlock()
		if _, err := o.sender.Send(context.Background(), req); err != nil {
			slog.Warn("send to partner failed", "url", req.URL, "err", err)
		}
	}
}

// recipientNode is the node a request goes to: its URL's scheme and host.
func recipientNode(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Scheme + "://" + u.Host
}
