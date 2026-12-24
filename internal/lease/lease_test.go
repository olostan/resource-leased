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

package lease

import (
	"context"
	"errors"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/olostan/resource-leased/internal/config"
	"github.com/olostan/resource-leased/internal/proc"
)

type fakeProc struct {
	mu   sync.Mutex
	pids map[int]uint64
	err  error
}

func (f *fakeProc) StartTime(pid int) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	if s, ok := f.pids[pid]; ok {
		return s, nil
	}
	return 0, proc.ErrDead
}

func (f *fakeProc) set(pid int, start uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if start == 0 {
		delete(f.pids, pid)
		return
	}
	f.pids[pid] = start
}

func setup(t *testing.T) (*Manager, *fakeProc) {
	t.Helper()
	c, err := config.Parse([]byte("resources: {gpu0: {aliases: [big]}, gpu1: {}}"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeProc{pids: map[int]uint64{1: 100, 2: 200, 3: 300}}
	return NewManager(c, f), f
}

func req(pid int, wait time.Duration) Request {
	return Request{Resource: "gpu0", PID: pid, TTL: time.Minute, Wait: wait}
}

func must(t *testing.T, m *Manager, r Request) Lease {
	t.Helper()
	l, err := m.Acquire(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

type outcome struct {
	lease Lease
	err   error
}

func async(ctx context.Context, m *Manager, r Request) <-chan outcome {
	ch := make(chan outcome, 1)
	go func() {
		l, err := m.Acquire(ctx, r)
		ch <- outcome{l, err}
	}()
	return ch
}

func waiters(t *testing.T, m *Manager, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); m.Status()[0].Waiters != n; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("never reached %d waiters", n)
		}
	}
}

func isBusy(err error) bool {
	var b *BusyError
	return errors.As(err, &b)
}

func TestBusyReleaseReacquire(t *testing.T) {
	m, _ := setup(t)
	a := must(t, m, req(1, 0))
	_, err := m.Acquire(context.Background(), Request{Resource: "big", PID: 2})
	var b *BusyError
	if !errors.As(err, &b) || b.Holder.ID != a.ID || b.Holder.RemainingSeconds != 60 {
		t.Fatalf("got %v", err)
	}
	// Someone else's pid or token releases nothing.
	for _, c := range []struct {
		id  string
		pid int
	}{{"", 2}, {"nope", 1}} {
		if ok, err := m.Release("gpu0", c.id, c.pid); ok || err != nil {
			t.Fatalf("%+v: %v %v", c, ok, err)
		}
	}
	if ok, _ := m.Release("gpu0", a.ID, 0); !ok {
		t.Fatal("release by token")
	}
	if ok, err := m.Release("gpu0", a.ID, 0); ok || err != nil {
		t.Fatal("second release must be a no-op")
	}
	second := must(t, m, req(1, 0))
	// A stale token must not release the new lease, even for the same pid.
	if ok, _ := m.Release("gpu0", a.ID, 1); ok {
		t.Fatal("stale token released a newer lease")
	}
	if ok, _ := m.Release("gpu0", "", 1); !ok || second.ID == a.ID {
		t.Fatal("release by pid")
	}
}

func TestInvalid(t *testing.T) {
	m, _ := setup(t)
	for _, r := range []Request{req(0, 0), req(99, 0), {Resource: "gpu0", PID: 1, TTL: -1}} {
		if _, err := m.Acquire(context.Background(), r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", r, err)
		}
	}
	if _, err := m.Acquire(context.Background(), Request{Resource: "gpu9", PID: 1}); !errors.Is(err, ErrUnknownResource) {
		t.Error(err)
	}
	if _, err := m.Release("gpu0", "", 0); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
}

func TestOverdueAndRenew(t *testing.T) {
	m, _ := setup(t)
	now := time.Unix(1000, 0)
	m.now = func() time.Time { return now }
	a := must(t, m, req(1, 0))
	now = now.Add(90 * time.Second)
	if got := m.Status()[0].Lease; got == nil || got.RemainingSeconds != -30 {
		t.Fatalf("overdue lease must stay held: %+v", got)
	}
	if _, err := m.Renew("gpu0", "", 2, time.Hour); !errors.Is(err, ErrNotHolder) {
		t.Fatal(err)
	}
	if l, err := m.Renew("gpu0", a.ID, 0, time.Hour); err != nil || l.RemainingSeconds != 3600 {
		t.Fatalf("%+v %v", l, err)
	}
}

func TestWaitersAreFIFO(t *testing.T) {
	m, _ := setup(t)
	a := must(t, m, req(1, 0))
	b := async(context.Background(), m, req(2, time.Minute))
	waiters(t, m, 1)
	c := async(context.Background(), m, req(3, time.Minute))
	waiters(t, m, 2)
	m.Release("gpu0", a.ID, 0)
	got := <-b
	if got.err != nil || got.lease.PID != 2 {
		t.Fatalf("%+v", got)
	}
	select {
	case x := <-c:
		t.Fatalf("third got it early: %+v", x)
	default:
	}
	m.Release("gpu0", got.lease.ID, 0)
	if x := <-c; x.err != nil || x.lease.PID != 3 {
		t.Fatalf("%+v", x)
	}
}

func TestWaitTimeoutAndCancel(t *testing.T) {
	m, _ := setup(t)
	a := must(t, m, req(1, 0))
	if _, err := m.Acquire(context.Background(), req(2, 10*time.Millisecond)); !isBusy(err) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	b := async(ctx, m, req(2, time.Minute))
	waiters(t, m, 1)
	cancel()
	if x := <-b; !errors.Is(x.err, context.Canceled) {
		t.Fatal(x.err)
	}
	m.Release("gpu0", a.ID, 0)
	if s := m.Status()[0]; s.Busy || s.Waiters != 0 {
		t.Fatalf("abandoned waiter got the lease: %+v", s)
	}
}

// Whatever the interleaving of cancel and release, a cancelled caller must
// never be left holding the lease.
func TestCancelRacesGrant(t *testing.T) {
	m, _ := setup(t)
	for i := 0; i < 200; i++ {
		a := must(t, m, req(1, 0))
		ctx, cancel := context.WithCancel(context.Background())
		b := async(ctx, m, req(2, time.Minute))
		waiters(t, m, 1)
		go cancel()
		go m.Release("gpu0", a.ID, 0)
		x := <-b
		if x.err == nil {
			m.Release("gpu0", x.lease.ID, 0)
		}
		// Release may not have run yet when the cancel won.
		m.Release("gpu0", a.ID, 0)
		if s := m.Status()[0]; s.Busy {
			t.Fatalf("iteration %d leaked %+v (outcome %v)", i, s.Lease, x.err)
		}
	}
}

func TestReclaim(t *testing.T) {
	m, f := setup(t)
	events, stop := m.Subscribe()
	defer stop()
	a := must(t, m, req(1, 0))
	b := async(context.Background(), m, req(2, time.Minute))
	waiters(t, m, 1)

	f.err = syscall.EMFILE // an unreadable /proc is not proof of death
	m.Sweep()
	f.err = nil
	select {
	case <-a.Done:
		t.Fatal("reclaimed on a read error")
	default:
	}

	f.set(1, 101) // PID reused by a new process
	m.Sweep()
	<-a.Done
	if x := <-b; x.err != nil || x.lease.PID != 2 {
		t.Fatalf("%+v", x)
	}
	var types []string
	for len(types) < 3 {
		types = append(types, (<-events).Type)
	}
	if types[0] != "acquire" || types[1] != "reclaim" || types[2] != "acquire" {
		t.Fatal(types)
	}

	// A dead waiter is dropped; a dead holder is reclaimed on demand.
	c := async(context.Background(), m, req(3, time.Minute))
	waiters(t, m, 1)
	f.set(3, 0)
	m.Sweep()
	if x := <-c; !errors.Is(x.err, ErrInvalid) {
		t.Fatal(x.err)
	}
	f.set(2, 0)
	f.set(3, 300)
	must(t, m, req(3, 0))
}

func TestHoldNeedsNoPID(t *testing.T) {
	m, _ := setup(t)
	l := must(t, m, Request{Resource: "gpu0", Hold: true})
	m.Sweep()
	if l.Bound != "connection" || !m.Status()[0].Busy {
		t.Fatalf("%+v", l)
	}
}
