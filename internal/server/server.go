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

// Package server exposes a lease.Manager as JSON over HTTP, served on a Unix
// socket and optionally on 127.0.0.1.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/olostan/resource-leased/internal/lease"
	"github.com/olostan/resource-leased/internal/telemetry"
	"github.com/olostan/resource-leased/internal/version"
)

// AcquireRequest is the body of POST /v1/acquire.
type AcquireRequest struct {
	Resource       string `json:"resource"`
	Use            string `json:"use,omitempty"`
	TTL            string `json:"ttl,omitempty"`
	Wait           string `json:"wait,omitempty"`
	Owner          string `json:"owner,omitempty"`
	PID            int    `json:"pid,omitempty"`
	Priority       string `json:"priority,omitempty"` // low, normal (default), high
	HoldConnection bool   `json:"hold_connection,omitempty"`
	// Progress streams {"queued":true,...} lines while waiting.
	Progress bool `json:"progress,omitempty"`
}

// ReleaseRequest is the body of POST /v1/release.
type ReleaseRequest struct {
	Resource string `json:"resource"`
	Token    string `json:"token,omitempty"`
	PID      int    `json:"pid,omitempty"`
}

// RenewRequest is the body of POST /v1/renew.
type RenewRequest struct {
	Resource string `json:"resource"`
	TTL      string `json:"ttl,omitempty"`
	Token    string `json:"token,omitempty"`
	PID      int    `json:"pid,omitempty"`
}

// Response is the body of acquire, release and renew responses.
type Response struct {
	Acquired bool              `json:"acquired,omitempty"`
	Queued   bool              `json:"queued,omitempty"`   // progress line: not decided yet
	Position int               `json:"position,omitempty"` // place in the queue
	Released *bool             `json:"released,omitempty"`
	Lease    *lease.Lease      `json:"lease,omitempty"` // yours, or the holder's when busy
	Env      map[string]string `json:"env,omitempty"`
	Holders  int               `json:"holders,omitempty"` // busy: how many leases block you
	Waiters  int               `json:"waiters,omitempty"`
	Error    string            `json:"error,omitempty"` // busy, not_holder, unknown_resource, invalid, unload_failed, shutting_down
	Message  string            `json:"message,omitempty"`
}

// StatusResponse is the body of GET /v1/status.
type StatusResponse struct {
	Version   string             `json:"version"`
	Resources []lease.Status     `json:"resources"`
	Queue     []lease.QueueEntry `json:"queue"`
}

// Handler returns the API handler. Without a collector there are no
// /v1/stats and /metrics endpoints.
func Handler(m *lease.Manager, collector ...*telemetry.Collector) http.Handler {
	mux := http.NewServeMux()
	if len(collector) > 0 {
		usage(mux, m, collector[0])
	}
	mux.HandleFunc("/v1/status", method(http.MethodGet, func(w http.ResponseWriter, r *http.Request) {
		write(w, http.StatusOK, StatusResponse{version.String(), m.Status(), m.Queue()})
	}))
	mux.HandleFunc("/v1/acquire", method(http.MethodPost, func(w http.ResponseWriter, r *http.Request) { acquire(m, w, r) }))
	mux.HandleFunc("/v1/release", method(http.MethodPost, func(w http.ResponseWriter, r *http.Request) {
		var q ReleaseRequest
		if !read(w, r, &q) {
			return
		}
		ok, err := m.Release(q.Resource, q.Token, q.PID)
		if err != nil {
			fail(w, err)
			return
		}
		write(w, http.StatusOK, Response{Released: &ok})
	}))
	mux.HandleFunc("/v1/renew", method(http.MethodPost, func(w http.ResponseWriter, r *http.Request) {
		var q RenewRequest
		if !read(w, r, &q) {
			return
		}
		ttl, err := duration("ttl", q.TTL)
		if err != nil {
			fail(w, err)
			return
		}
		l, err := m.Renew(q.Resource, q.Token, q.PID, ttl)
		if err != nil {
			fail(w, err)
			return
		}
		write(w, http.StatusOK, Response{Lease: &l})
	}))
	mux.HandleFunc("/v1/events", method(http.MethodGet, func(w http.ResponseWriter, r *http.Request) { events(m, w, r) }))
	return mux
}

// LocalOnly protects the TCP listener from web pages: browsers send Origin on
// cross-origin writes, and a DNS-rebinding page has a foreign Host.
func LocalOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if (host != "127.0.0.1" && host != "localhost") || r.Header.Get("Origin") != "" {
			write(w, http.StatusForbidden, Response{Error: "forbidden", Message: "browser or non-local request"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func acquire(m *lease.Manager, w http.ResponseWriter, r *http.Request) {
	var q AcquireRequest
	if !read(w, r, &q) {
		return
	}
	ttl, err := duration("ttl", q.TTL)
	if err != nil {
		fail(w, err)
		return
	}
	wait, err := duration("wait", q.Wait)
	if err != nil {
		fail(w, err)
		return
	}
	priority, err := lease.ParsePriority(q.Priority)
	if err != nil {
		fail(w, err)
		return
	}
	flusher, canStream := w.(http.Flusher)
	if (q.HoldConnection || q.Progress) && !canStream {
		fail(w, fmt.Errorf("%w: streaming unsupported", lease.ErrInvalid))
		return
	}

	// Once a line has been streamed the status is already 200, so later
	// outcomes, including errors, are further lines.
	streaming := false
	send := func(resp Response) error {
		if !streaming {
			w.Header().Set("Content-Type", "application/x-ndjson")
			streaming = true
		}
		err := json.NewEncoder(w).Encode(resp)
		flusher.Flush()
		return err
	}
	req := lease.Request{
		Resource: q.Resource, Use: q.Use, Owner: q.Owner, PID: q.PID, Hold: q.HoldConnection, TTL: ttl, Wait: wait, Priority: priority,
	}
	if q.Progress {
		req.Notify = func(e lease.QueueEntry) {
			send(Response{Queued: true, Position: e.Position, Lease: e.Blocker})
		}
	}
	l, err := m.Acquire(r.Context(), req)
	if err != nil {
		if streaming {
			_, resp := failure(err)
			send(resp)
			return
		}
		fail(w, err)
		return
	}
	resp := Response{Acquired: true, Lease: &l, Env: m.Env(l.Resource)}
	if !q.HoldConnection {
		if streaming {
			send(resp)
			return
		}
		write(w, http.StatusOK, resp)
		return
	}

	// Stream-bound lease: one JSON line now, then the connection is the lease.
	defer m.Release(l.Resource, l.ID, 0)
	if send(resp) != nil {
		return
	}
	select {
	case <-r.Context().Done():
	case <-l.Done: // released through the API, or the pid died
		released := true
		send(Response{Released: &released})
	}
}

func usage(mux *http.ServeMux, m *lease.Manager, c *telemetry.Collector) {
	mux.HandleFunc("/v1/stats", method(http.MethodGet, func(w http.ResponseWriter, r *http.Request) {
		since := 24 * time.Hour
		if s := r.URL.Query().Get("since"); s != "" {
			var err error
			if since, err = duration("since", s); err != nil {
				fail(w, err)
				return
			}
		}
		stats, err := c.Stats(since)
		if err != nil {
			fail(w, err)
			return
		}
		write(w, http.StatusOK, stats)
	}))
	mux.HandleFunc("/metrics", method(http.MethodGet, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		c.WriteMetrics(w, m.Status())
	}))
}

func events(m *lease.Manager, w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		fail(w, fmt.Errorf("%w: streaming unsupported", lease.ErrInvalid))
		return
	}
	ch, stop := m.Subscribe()
	defer stop()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()
	keepalive := time.NewTicker(30 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			fmt.Fprint(w, ": keepalive\n\n")
		case e := <-ch:
			data, _ := json.Marshal(e)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Type, data)
		}
		flusher.Flush()
	}
}

func method(want string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != want {
			w.Header().Set("Allow", want)
			write(w, http.StatusMethodNotAllowed, Response{Error: "invalid", Message: "use " + want})
			return
		}
		h(w, r)
	}
}

// read consumes the whole body: net/http only notices a client disconnect
// (which cancels a waiting or held acquire) once the body has hit EOF.
func read(w http.ResponseWriter, r *http.Request, v any) bool {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err == nil {
		err = json.Unmarshal(data, v)
	}
	if err != nil {
		fail(w, fmt.Errorf("%w: bad JSON body: %v", lease.ErrInvalid, err))
		return false
	}
	return true
}

func duration(name, s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%w: %s: bad duration %q", lease.ErrInvalid, name, s)
	}
	return d, nil
}

func fail(w http.ResponseWriter, err error) {
	code, resp := failure(err)
	write(w, code, resp)
}

func failure(err error) (int, Response) {
	resp := Response{Message: err.Error()}
	code := http.StatusInternalServerError
	var busy *lease.BusyError
	switch {
	case errors.As(err, &busy):
		code, resp.Error, resp.Lease, resp.Waiters = http.StatusConflict, "busy", &busy.Holder, busy.Waiters
		resp.Holders = busy.Holders
	case errors.Is(err, lease.ErrNotHolder):
		code, resp.Error = http.StatusConflict, "not_holder"
	case errors.Is(err, lease.ErrUnknownResource):
		code, resp.Error = http.StatusNotFound, "unknown_resource"
	case errors.Is(err, lease.ErrInvalid):
		code, resp.Error = http.StatusBadRequest, "invalid"
	case errors.Is(err, lease.ErrUnload):
		code, resp.Error = http.StatusBadGateway, "unload_failed"
	case errors.Is(err, context.Canceled):
		code, resp.Error, resp.Message = http.StatusServiceUnavailable, "shutting_down", "daemon is shutting down"
	default:
		resp.Error = "internal"
	}
	return code, resp
}

func write(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
