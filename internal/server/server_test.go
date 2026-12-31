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

package server_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/olostan/resource-leased/internal/client"
	"github.com/olostan/resource-leased/internal/config"
	"github.com/olostan/resource-leased/internal/lease"
	"github.com/olostan/resource-leased/internal/server"
	"github.com/olostan/resource-leased/internal/telemetry"
)

type alive struct{}

func (alive) StartTime(int) (uint64, error) { return 1, nil }

func setup(t *testing.T) (*lease.Manager, *httptest.Server, *client.Client) {
	t.Helper()
	c, err := config.Parse([]byte("resources: {gpu0: {env: {CUDA_VISIBLE_DEVICES: '0'}}}"))
	if err != nil {
		t.Fatal(err)
	}
	m := lease.NewManager(c, alive{})
	s := httptest.NewServer(server.LocalOnly(server.Handler(m)))
	t.Cleanup(s.Close)
	return m, s, &client.Client{HTTP: s.Client(), Base: s.URL}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out: " + what)
		}
	}
}

func TestAPI(t *testing.T) {
	_, _, c := setup(t)
	ctx := context.Background()
	got, err := c.Post(ctx, "/v1/acquire", server.AcquireRequest{Resource: "gpu0", PID: 7, TTL: "10m", Owner: "a"})
	if err != nil || !got.Acquired || got.Env["CUDA_VISIBLE_DEVICES"] != "0" {
		t.Fatalf("%+v %v", got, err)
	}
	busy, _ := c.Post(ctx, "/v1/acquire", server.AcquireRequest{Resource: "gpu0", PID: 8})
	if busy.Error != "busy" || busy.Lease.ID != got.Lease.ID || busy.Lease.Owner != "a" {
		t.Fatalf("%+v", busy)
	}
	r, _ := c.Post(ctx, "/v1/renew", server.RenewRequest{Resource: "gpu0", Token: got.Lease.ID, TTL: "1h"})
	if r.Lease == nil || r.Lease.RemainingSeconds != 3600 {
		t.Fatalf("%+v", r)
	}
	rel, _ := c.Post(ctx, "/v1/release", server.ReleaseRequest{Resource: "gpu0", PID: 7})
	if rel.Released == nil || !*rel.Released {
		t.Fatalf("%+v", rel)
	}
	for body, want := range map[*server.AcquireRequest]string{
		{Resource: "nope", PID: 1}:             "unknown_resource",
		{Resource: "gpu0"}:                     "invalid",
		{Resource: "gpu0", PID: 1, TTL: "abc"}: "invalid",
	} {
		if got, _ := c.Post(ctx, "/v1/acquire", body); got.Error != want {
			t.Errorf("%+v: %+v", body, got)
		}
	}
}

func TestDisconnectWithdrawsWaiterAndReleasesHold(t *testing.T) {
	m, s, _ := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.URL+"/v1/acquire",
		strings.NewReader(`{"resource":"gpu0","hold_connection":true}`))
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var first server.Response
	line, _ := bufio.NewReader(resp.Body).ReadBytes('\n')
	if err := json.Unmarshal(line, &first); err != nil || first.Lease.Bound != "connection" {
		t.Fatalf("%s %v", line, err)
	}

	wctx, wcancel := context.WithCancel(context.Background())
	go func() {
		r, _ := http.NewRequestWithContext(wctx, http.MethodPost, s.URL+"/v1/acquire",
			strings.NewReader(`{"resource":"gpu0","pid":5,"wait":"1m"}`))
		if resp, err := s.Client().Do(r); err == nil {
			resp.Body.Close()
		}
	}()
	eventually(t, "waiter queued", func() bool { return m.Status()[0].Waiters == 1 })
	wcancel()
	eventually(t, "waiter withdrawn", func() bool { return m.Status()[0].Waiters == 0 })

	cancel()
	eventually(t, "hold released", func() bool { return !m.Status()[0].Busy })
}

func TestHoldStreamEndsOnAPIRelease(t *testing.T) {
	m, s, _ := setup(t)
	resp, err := s.Client().Post(s.URL+"/v1/acquire", "application/json",
		strings.NewReader(`{"resource":"gpu0","hold_connection":true}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	br.ReadBytes('\n')
	m.Release("gpu0", m.Status()[0].Lease.ID, 0)
	rest, err := io.ReadAll(br)
	if err != nil || !strings.Contains(string(rest), `"released":true`) {
		t.Fatalf("%q %v", rest, err)
	}
}

func TestEvents(t *testing.T) {
	m, s, _ := setup(t)
	resp, err := s.Client().Get(s.URL + "/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	br.ReadString('\n') // ": connected" is sent after subscribing
	br.ReadString('\n')
	m.Acquire(context.Background(), lease.Request{Resource: "gpu0", PID: 1})
	if line, _ := br.ReadString('\n'); line != "event: acquire\n" {
		t.Fatalf("%q", line)
	}
}

func TestBrowserRequestsRejected(t *testing.T) {
	_, s, _ := setup(t)
	for name, mutate := range map[string]func(*http.Request){
		"origin":    func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") },
		"rebinding": func(r *http.Request) { r.Host = "evil.example" },
	} {
		req, _ := http.NewRequest(http.MethodGet, s.URL+"/v1/status", nil)
		mutate(req)
		resp, err := s.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
	}
}

func TestUnixSocket(t *testing.T) {
	path := filepath.Join(shortDir(t), "s.sock")
	l, unlock, err := server.ListenUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if fi, _ := os.Stat(path); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	if _, _, err := server.ListenUnix(path); err == nil {
		t.Fatal("second daemon must be refused")
	}
	c, _ := config.Parse([]byte("resources: {gpu0: {}}"))
	s := &http.Server{Handler: server.Handler(lease.NewManager(c, alive{}))}
	go s.Serve(l)
	defer s.Close()
	st, err := client.New(path).Status(context.Background())
	if err != nil || len(st.Resources) != 1 {
		t.Fatalf("%+v %v", st, err)
	}

	regular := filepath.Join(t.TempDir(), "file")
	os.WriteFile(regular, []byte("keep"), 0o600)
	if _, _, err := server.ListenUnix(regular); err == nil {
		t.Fatal("must not delete a regular file")
	}
}

func TestSharedUseAndUnloadFailure(t *testing.T) {
	cfg, err := config.Parse([]byte("resources: {gpu0: {}, llm: {requires: [gpu0], shared_by: use, unload: [x]}}"))
	if err != nil {
		t.Fatal(err)
	}
	m := lease.NewManager(cfg, alive{})
	m.RunUnload = func(context.Context, []string, []string) error { return io.ErrUnexpectedEOF }
	s := httptest.NewServer(server.Handler(m))
	defer s.Close()
	c := &client.Client{HTTP: s.Client(), Base: s.URL}
	ctx := context.Background()

	for _, pid := range []int{1, 2} {
		got, err := c.Post(ctx, "/v1/acquire", server.AcquireRequest{Resource: "llm", Use: "qwen4", PID: pid})
		if err != nil || !got.Acquired || got.Lease.Use != "qwen4" {
			t.Fatalf("%+v %v", got, err)
		}
	}
	busy, _ := c.Post(ctx, "/v1/acquire", server.AcquireRequest{Resource: "gpu0", PID: 3})
	if busy.Error != "busy" || busy.Holders != 2 || busy.Lease.Resource != "llm" {
		t.Fatalf("%+v", busy)
	}
	for _, pid := range []int{1, 2} {
		c.Post(ctx, "/v1/release", server.ReleaseRequest{Resource: "llm", PID: pid})
	}
	failed, _ := c.Post(ctx, "/v1/acquire", server.AcquireRequest{Resource: "gpu0", PID: 3})
	if failed.Error != "unload_failed" || failed.Acquired {
		t.Fatalf("%+v", failed)
	}
}

func TestProgressStreamQueueStatsAndMetrics(t *testing.T) {
	cfg, err := config.Parse([]byte("resources: {gpu0: {}}"))
	if err != nil {
		t.Fatal(err)
	}
	m := lease.NewManager(cfg, alive{})
	tel := telemetry.New(filepath.Join(t.TempDir(), "h.jsonl"))
	m.Observe = tel.Record
	s := httptest.NewServer(server.Handler(m, tel))
	defer s.Close()
	c := &client.Client{HTTP: s.Client(), Base: s.URL}
	ctx := context.Background()

	first, _ := c.Post(ctx, "/v1/acquire", server.AcquireRequest{Resource: "gpu0", PID: 1, Owner: "a"})

	// Times out while queued: the failure arrives in-band after the progress.
	var positions []int
	out, err := c.PostProgress(ctx, "/v1/acquire",
		server.AcquireRequest{Resource: "gpu0", PID: 2, Wait: "50ms", Progress: true},
		func(q server.Response) { positions = append(positions, q.Position) })
	if err != nil || out.Error != "busy" || len(positions) != 1 || positions[0] != 1 {
		t.Fatalf("%+v %v %v", out, positions, err)
	}

	// Granted after queueing.
	out, err = c.PostProgress(ctx, "/v1/acquire",
		server.AcquireRequest{Resource: "gpu0", PID: 3, Wait: "1m", Progress: true},
		func(server.Response) {
			var st server.StatusResponse
			if err := c.Get(ctx, "/v1/status", &st); err != nil || len(st.Queue) != 1 || st.Queue[0].PID != 3 {
				t.Errorf("queue: %+v %v", st.Queue, err)
			}
			m.Release("gpu0", first.Lease.ID, 0)
		})
	if err != nil || !out.Acquired {
		t.Fatalf("%+v %v", out, err)
	}

	var stats telemetry.Stats
	if err := c.Get(ctx, "/v1/stats?since=1h", &stats); err != nil || len(stats.Rows) == 0 {
		t.Fatalf("%+v %v", stats, err)
	}
	resp, err := s.Client().Get(s.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `event="abandoned"} 1`) {
		t.Fatalf("%s", body)
	}
}

// shortDir is a temporary directory short enough for socket paths on macOS.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "rl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestSharedSocketPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions apply on Windows")
	}
	path := filepath.Join(shortDir(t), "s.sock")
	l, unlock, err := server.ListenUnix(path, server.Permissions{Mode: 0o660})
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	defer l.Close()
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o660 {
		t.Errorf("mode %v", fi.Mode())
	}
}
