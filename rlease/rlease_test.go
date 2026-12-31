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

package rlease_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/olostan/resource-leased/internal/config"
	"github.com/olostan/resource-leased/internal/lease"
	"github.com/olostan/resource-leased/internal/server"
	"github.com/olostan/resource-leased/rlease"
)

type alive struct{}

func (alive) StartTime(int) (uint64, error) { return 1, nil }

// The tests run the real daemon handler in-process.
func daemon(t *testing.T) (*lease.Manager, *http.Server, *rlease.Client) {
	t.Helper()
	c, err := config.Parse([]byte(`resources:
  gpu0: {env: {CUDA_VISIBLE_DEVICES: "0", OTHER: x}}
  llm: {requires: [gpu0], shared_by: use, endpoint: "http://127.0.0.1:8080"}
`))
	if err != nil {
		t.Fatal(err)
	}
	m := lease.NewManager(c, alive{})
	dir, err := os.MkdirTemp("", "rl") // short, for macOS socket paths
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s.sock")
	l, unlock, err := server.ListenUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{Handler: server.Handler(m)}
	go s.Serve(l)
	t.Cleanup(func() { s.Close(); unlock() })
	return m, s, &rlease.Client{Socket: path}
}

func busy(m *lease.Manager) bool { return m.Status()[0].Busy }

func TestAcquireShareRelease(t *testing.T) {
	m, _, c := daemon(t)
	ctx := context.Background()
	a, err := c.Acquire(ctx, rlease.Request{Resource: "llm", Use: "q", Priority: rlease.Low, TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.Acquire(ctx, rlease.Request{Resource: "llm", Use: "q"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Acquire(ctx, rlease.Request{Resource: "gpu0"}); !errors.Is(err, rlease.ErrBusy) {
		t.Fatal(err)
	}
	a.Release()
	a.Release()
	b.Release()
	// Release is synchronous: no waiting needed.
	if busy(m) {
		t.Fatal("still held after Release")
	}
	if a.Context().Err() == nil {
		t.Fatal("context outlived the lease")
	}
	g, err := c.Acquire(ctx, rlease.Request{Resource: "gpu0"})
	if err != nil || g.DeviceEnv()["CUDA_VISIBLE_DEVICES"] != "0" || len(g.DeviceEnv()) != 1 || len(g.Env) != 2 {
		t.Fatalf("%+v %v", g, err)
	}
	g.Release()
	res, err := c.Resources(ctx)
	if err != nil || len(res) != 2 || res[1].Endpoint != "http://127.0.0.1:8080" || !res[1].Shared {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestQueueCancelAndLoss(t *testing.T) {
	m, s, c := daemon(t)
	ctx := context.Background()
	a, err := c.Acquire(ctx, rlease.Request{Resource: "gpu0"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Acquire(ctx, rlease.Request{Resource: "gpu0", Wait: 20 * time.Millisecond}); !errors.Is(err, rlease.ErrBusy) {
		t.Fatal("timeout:", err)
	}

	cctx, cancel := context.WithCancel(ctx)
	_, err = c.Acquire(cctx, rlease.Request{Resource: "gpu0", Wait: time.Minute, OnQueued: func(int) { cancel() }})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("cancel:", err)
	}

	position := 0
	b, err := c.Acquire(ctx, rlease.Request{Resource: "gpu0", Wait: time.Minute,
		OnQueued: func(p int) { position = p; a.Release() }})
	if err != nil || position != 1 {
		t.Fatal(position, err)
	}
	// The daemon taking the lease away is visible to the holder.
	m.Release("gpu0", b.ID, 0)
	select {
	case <-b.Context().Done():
	case <-time.After(5 * time.Second):
		t.Fatal("loss not reported")
	}

	// So is cancelling the caller's context, which also releases.
	hctx, hcancel := context.WithCancel(ctx)
	if _, err := c.Acquire(hctx, rlease.Request{Resource: "gpu0"}); err != nil {
		t.Fatal(err)
	}
	hcancel()
	for deadline := time.Now().Add(5 * time.Second); busy(m); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("not released on cancel")
		}
	}

	d, err := c.Acquire(ctx, rlease.Request{Resource: "gpu0"})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	<-d.Context().Done()
	if err := d.Release(); !errors.Is(err, rlease.ErrUnavailable) {
		t.Fatal(err)
	}
}

func TestErrorsAndDisabled(t *testing.T) {
	_, _, c := daemon(t)
	ctx := context.Background()
	if _, err := c.Acquire(ctx, rlease.Request{Resource: "nope"}); !errors.Is(err, rlease.ErrRefused) {
		t.Fatal(err)
	}
	gone := &rlease.Client{Socket: filepath.Join(t.TempDir(), "none")}
	if _, err := gone.Acquire(ctx, rlease.Request{Resource: "gpu0"}); !errors.Is(err, rlease.ErrUnavailable) {
		t.Fatal(err)
	}
	gone.Disabled = true
	l, err := gone.Acquire(ctx, rlease.Request{Resource: "gpu0"})
	if err != nil || l.Context().Err() != nil || l.Release() != nil {
		t.Fatal(err)
	}
}

func TestTCP(t *testing.T) {
	m, _, _ := daemon(t)
	s := httptest.NewServer(server.LocalOnly(server.Handler(m)))
	defer s.Close()
	l, err := (&rlease.Client{URL: s.URL}).Acquire(context.Background(), rlease.Request{Resource: "gpu0"})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Release(); err != nil || busy(m) {
		t.Fatal(err)
	}
}
