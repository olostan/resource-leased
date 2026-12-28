// Copyright 2026 Valentyn Shybanov
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// SPDX-License-Identifier: Apache-2.0

// Package rlease is the Go client of resource-leased, a daemon that lets
// programs take turns on shared GPUs and model servers.
//
// A lease is bound to an open connection: it ends when you call Release or when
// your process exits, so there is no token or PID to manage.
//
//	lease, err := rlease.New().Acquire(ctx, rlease.Request{Resource: "llm", Use: "qwen4", Wait: 5 * time.Minute})
//	if errors.Is(err, rlease.ErrBusy) {
//		return err // try later
//	}
//	if err != nil {
//		return err // do not use the resource
//	}
//	defer lease.Release()
//	work(lease.Context()) // cancelled if the lease is lost
//
// Leases are cooperative scheduling, not isolation.
package rlease

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	// ErrBusy means someone else holds the resource. It is a delay, not a failure.
	ErrBusy = errors.New("rlease: resource is busy")
	// ErrUnavailable means the daemon cannot be reached or stopped answering.
	ErrUnavailable = errors.New("rlease: daemon unavailable")
	// ErrRefused means the daemon rejected the request: unknown resource,
	// invalid value or failed unload command.
	ErrRefused = errors.New("rlease: request refused")
)

// Priority orders the queue. It never interrupts a holder.
type Priority string

// Priorities. The zero value is Normal.
const (
	Low    Priority = "low"
	Normal Priority = "normal"
	High   Priority = "high"
)

// Client talks to the daemon. The zero value uses the default Unix socket.
type Client struct {
	// Socket is the Unix socket path. Default: $RLEASE_SOCKET, else
	// $XDG_RUNTIME_DIR/resource-leased.sock, else the daemon's fallbacks.
	Socket string
	// URL, if set, is used instead of Socket, e.g. "http://127.0.0.1:17420".
	URL string
	// Disabled grants every request without contacting a daemon, for hosts
	// where nothing is shared. It is never chosen automatically.
	Disabled bool
}

// New returns a client for the default socket.
func New() *Client { return &Client{} }

// Request asks for a lease.
type Request struct {
	Resource string
	Use      string        // e.g. a model name; equal values share a shared resource
	Owner    string        // label others see; default: the program name
	Priority Priority      // place in the queue
	TTL      time.Duration // estimate shown to others; 0 means the daemon's default
	Wait     time.Duration // how long to queue if busy; 0 means fail at once
	// OnQueued, if set, is called with your place in the queue when it changes.
	OnQueued func(position int)
}

// Lease is a granted lease.
type Lease struct {
	ID       string
	Resource string
	Env      map[string]string // hints from the daemon's configuration

	ctx     context.Context
	release func() error
}

// Context is cancelled when the lease is released or lost, for example because
// the daemon restarted. It inherits the values and cancellation of the context
// given to Acquire. Stop using the resource when it is done.
func (l *Lease) Context() context.Context { return l.ctx }

// Release ends the lease and returns once the daemon has freed the resource.
// It is safe to call more than once.
func (l *Lease) Release() error { return l.release() }

var deviceVariables = []string{"CUDA_VISIBLE_DEVICES", "CUDA_DEVICE_ORDER", "ROCR_VISIBLE_DEVICES", "HIP_VISIBLE_DEVICES", "NVIDIA_VISIBLE_DEVICES"}

// DeviceEnv returns only the entries of Env that select devices, which are safe
// to pass to a child process.
func (l *Lease) DeviceEnv() map[string]string {
	out := map[string]string{}
	for _, k := range deviceVariables {
		if v, ok := l.Env[k]; ok {
			out[k] = v
		}
	}
	return out
}

// Resource describes something that can be leased.
type Resource struct {
	Name        string            `json:"name"`
	Aliases     []string          `json:"aliases"`
	Description string            `json:"description"`
	Endpoint    string            `json:"endpoint"`
	Labels      map[string]string `json:"labels"`
	Env         map[string]string `json:"env"`
	Requires    []string          `json:"requires"`
	Shared      bool              `json:"shared"`
	Busy        bool              `json:"busy"`
}

type reply struct {
	Acquired bool `json:"acquired"`
	Queued   bool `json:"queued"`
	Position int  `json:"position"`
	Lease    *struct {
		ID       string `json:"lease_id"`
		Resource string `json:"resource"`
	} `json:"lease"`
	Env     map[string]string `json:"env"`
	Error   string            `json:"error"`
	Message string            `json:"message"`
}

func (c *Client) socket() string {
	for _, p := range []string{c.Socket, os.Getenv("RLEASE_SOCKET")} {
		if p != "" {
			return p
		}
	}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(dir, "resource-leased.sock")
	}
	p := fmt.Sprintf("/run/user/%d/resource-leased.sock", os.Getuid())
	if _, err := os.Lstat(p); err == nil {
		return p
	}
	return fmt.Sprintf("/tmp/resource-leased-%d.sock", os.Getuid())
}

func (c *Client) transport() (*http.Client, string) {
	if c.URL != "" {
		return &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}, strings.TrimRight(c.URL, "/")
	}
	path := c.socket()
	return &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			// Do not talk to another user's socket in the shared /tmp.
			fi, err := os.Lstat(path)
			if err != nil {
				return nil, err
			}
			if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
				return nil, fmt.Errorf("%s is owned by uid %d", path, st.Uid)
			}
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}}, "http://localhost"
}

func (c *Client) post(ctx context.Context, hc *http.Client, url string, body any) (*http.Response, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return hc.Do(req)
}

// Acquire takes the lease, queueing for up to r.Wait. Cancelling ctx withdraws
// a queued request and ends a granted lease.
func (c *Client) Acquire(ctx context.Context, r Request) (*Lease, error) {
	if c.Disabled {
		lctx, cancel := context.WithCancel(ctx)
		return &Lease{Resource: r.Resource, Env: map[string]string{}, ctx: lctx,
			release: func() error { cancel(); return nil }}, ctx.Err()
	}
	if r.Owner == "" {
		r.Owner = filepath.Base(os.Args[0])
	}
	body := map[string]any{"resource": r.Resource, "use": r.Use, "owner": r.Owner,
		"priority": r.Priority, "hold_connection": true, "progress": true}
	if r.TTL > 0 {
		body["ttl"] = r.TTL.String()
	}
	if r.Wait > 0 {
		body["wait"] = r.Wait.String()
	}

	// The stream outlives ctx's cancellation just long enough for Release to
	// be explicit; cancelling ctx closes it, which releases the lease.
	sctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, cancel)
	var resp *http.Response
	fail := func(err error) (*Lease, error) {
		stop()
		cancel()
		if resp != nil {
			resp.Body.Close()
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	hc, base := c.transport()
	resp, err := c.post(sctx, hc, base+"/v1/acquire", body)
	if err != nil {
		return fail(fmt.Errorf("%w: %w", ErrUnavailable, err))
	}
	lines := bufio.NewReader(resp.Body)
	var got reply
	for {
		line, err := lines.ReadBytes('\n')
		if len(line) == 0 {
			return fail(fmt.Errorf("%w: connection closed before a grant: %v", ErrUnavailable, err))
		}
		got = reply{}
		if err := json.Unmarshal(line, &got); err != nil {
			return fail(fmt.Errorf("%w: bad reply: %w", ErrUnavailable, err))
		}
		if !got.Queued {
			break
		}
		if r.OnQueued != nil {
			r.OnQueued(got.Position)
		}
	}
	// Messages only: busy replies carry other owners' tokens.
	switch {
	case got.Error == "busy":
		return fail(fmt.Errorf("%w: %s", ErrBusy, got.Message))
	case got.Error == "shutting_down":
		return fail(fmt.Errorf("%w: %s", ErrUnavailable, got.Message))
	case got.Error != "":
		return fail(fmt.Errorf("%w: %s", ErrRefused, got.Message))
	case !got.Acquired || got.Lease == nil:
		return fail(fmt.Errorf("%w: unexpected reply", ErrUnavailable))
	}

	lctx, lost := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() { // another line, or the end of the stream, means it is gone
		defer close(ended)
		lines.ReadBytes('\n')
		lost()
	}()
	var once sync.Once
	var releaseErr error
	l := &Lease{ID: got.Lease.ID, Resource: got.Lease.Resource, Env: got.Env, ctx: lctx}
	l.release = func() error {
		once.Do(func() {
			// An explicit release is complete when it returns. If it fails,
			// closing the stream releases anyway.
			rctx, done := context.WithTimeout(context.Background(), 5*time.Second)
			defer done()
			rr, err := c.post(rctx, hc, base+"/v1/release", map[string]any{"resource": l.Resource, "token": l.ID})
			if err != nil {
				releaseErr = fmt.Errorf("%w: %w", ErrUnavailable, err)
			} else {
				io.Copy(io.Discard, rr.Body)
				rr.Body.Close()
			}
			stop()
			cancel()
			<-ended
			resp.Body.Close()
		})
		return releaseErr
	}
	return l, nil
}

// Resources lists what can be leased. Match Endpoint to the server you call.
func (c *Client) Resources(ctx context.Context) ([]Resource, error) {
	if c.Disabled {
		return nil, nil
	}
	hc, base := c.transport()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/status", nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	var out struct {
		Resources []Resource `json:"resources"`
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: HTTP %d", ErrUnavailable, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return out.Resources, nil
}
