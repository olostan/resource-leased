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
	"slices"
	"testing"
	"time"

	"github.com/olostan/resource-leased/internal/config"
)

func composite(t *testing.T) (*Manager, *fakeProc, *[]string) {
	t.Helper()
	c, err := config.Parse([]byte(`resources:
  gpu0: {}
  gpu1: {}
  other: {}
  llm: {requires: [gpu0, gpu1], shared_by: use, unload: [unload-llm]}
`))
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeProc{pids: map[int]uint64{}}
	for pid := 1; pid <= 9; pid++ {
		f.pids[pid] = 1
	}
	m := NewManager(c, f)
	var unloads []string
	m.RunUnload = func(_ context.Context, argv, env []string) error {
		unloads = append(unloads, argv[0]+" "+env[0])
		return nil
	}
	return m, f, &unloads
}

func on(resource, use string, pid int, wait time.Duration) Request {
	return Request{Resource: resource, Use: use, PID: pid, TTL: time.Minute, Wait: wait}
}

func state(m *Manager, name string) Status {
	for _, s := range m.Status() {
		if s.Name == name {
			return s
		}
	}
	panic(name)
}

func queued(t *testing.T, m *Manager, name string, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); state(m, name).Waiters != n; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s never reached %d waiters", name, n)
		}
	}
}

func refused(t *testing.T, m *Manager, r Request) *BusyError {
	t.Helper()
	_, err := m.Acquire(context.Background(), r)
	var b *BusyError
	if !errors.As(err, &b) {
		t.Fatalf("%+v: want busy, got %v", r, err)
	}
	return b
}

func pending(t *testing.T, ch <-chan outcome) {
	t.Helper()
	select {
	case o := <-ch:
		t.Fatalf("finished early: %+v", o)
	default:
	}
}

func TestSharing(t *testing.T) {
	m, _, unloads := composite(t)
	long := on("llm", "qwen4", 1, 0)
	long.TTL = time.Hour
	a := must(t, m, long)
	b := must(t, m, on("llm", "qwen4", 2, 0))
	refused(t, m, on("llm", "qwen3", 3, 0))
	refused(t, m, on("llm", "", 3, 0)) // no use means exclusive
	busy := refused(t, m, on("gpu1", "", 3, 0))
	if busy.Holders != 2 || busy.Holder.ID != a.ID {
		t.Fatalf("want the longest of two holders: %+v", busy)
	}
	must(t, m, on("other", "", 3, 0))
	for _, name := range []string{"llm", "gpu0", "gpu1"} {
		if s := state(m, name); !s.Busy || len(s.Leases) != 2 || s.Lease.ID != a.ID {
			t.Fatalf("%s: %+v", name, s)
		}
	}
	// Releasing a member by token or pid does not touch the composite lease.
	if ok, _ := m.Release("gpu0", a.ID, 0); ok {
		t.Fatal("released through a member")
	}
	m.Release("llm", a.ID, 0)
	if s := state(m, "gpu0"); len(s.Leases) != 1 || s.Lease.ID != b.ID {
		t.Fatalf("%+v", s)
	}
	if len(*unloads) != 0 {
		t.Fatalf("leasing llm itself must not unload: %v", *unloads)
	}
}

func TestExclusiveUseIsNotJoinable(t *testing.T) {
	m, _, _ := composite(t)
	must(t, m, on("llm", "", 1, 0))
	refused(t, m, on("llm", "qwen4", 2, 0))
	refused(t, m, on("llm", "", 2, 0))
}

func TestMemberBlocksCompositeAtomically(t *testing.T) {
	m, _, unloads := composite(t)
	a := must(t, m, on("gpu0", "", 1, 0))
	if want := []string{"unload-llm RLEASE_RESOURCE=gpu0"}; !slices.Equal(*unloads, want) {
		t.Fatal(*unloads)
	}
	llm := async(context.Background(), m, on("llm", "qwen4", 2, time.Minute))
	queued(t, m, "llm", 1)
	if state(m, "gpu1").Busy {
		t.Fatal("a waiting composite must not hold part of its resources")
	}
	// gpu1 is free but reserved for the queued composite.
	if b := refused(t, m, on("gpu1", "", 3, 0)); b.Holder.ID != a.ID {
		t.Fatalf("%+v", b)
	}
	m.Release("gpu0", a.ID, 0)
	if o := <-llm; o.err != nil {
		t.Fatal(o.err)
	}
}

func TestJoinersDoNotStarveWaiters(t *testing.T) {
	m, _, _ := composite(t)
	a := must(t, m, on("llm", "qwen4", 1, 0))
	train := async(context.Background(), m, on("gpu0", "", 2, time.Minute))
	queued(t, m, "gpu0", 1)
	refused(t, m, on("llm", "qwen4", 3, 0))
	join := async(context.Background(), m, on("llm", "qwen4", 3, time.Minute))
	queued(t, m, "llm", 2)
	m.Release("llm", a.ID, 0)
	got := <-train
	if got.err != nil {
		t.Fatal(got.err)
	}
	pending(t, join)
	m.Release("gpu0", got.lease.ID, 0)
	if o := <-join; o.err != nil {
		t.Fatal(o.err)
	}
}

// Removing a queued request must wake the ones it was holding back.
func TestAbandonedWaiterUnblocksOthers(t *testing.T) {
	for name, abandon := range map[string]func(*fakeProc, context.CancelFunc, *Manager){
		"cancel":  func(_ *fakeProc, cancel context.CancelFunc, _ *Manager) { cancel() },
		"process": func(f *fakeProc, _ context.CancelFunc, m *Manager) { f.set(2, 0); m.Sweep() },
	} {
		t.Run(name, func(t *testing.T) {
			m, f, _ := composite(t)
			must(t, m, on("llm", "qwen4", 1, 0))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			other := async(ctx, m, on("llm", "qwen3", 2, time.Minute))
			queued(t, m, "llm", 1)
			join := async(context.Background(), m, on("llm", "qwen4", 3, time.Minute))
			queued(t, m, "llm", 2)
			abandon(f, cancel, m)
			<-other
			if o := <-join; o.err != nil {
				t.Fatal(o.err)
			}
		})
	}
}

func TestReleaseByPIDReleasesAllOfIts(t *testing.T) {
	m, _, _ := composite(t)
	must(t, m, on("llm", "qwen4", 1, 0))
	must(t, m, on("llm", "qwen4", 1, 0))
	must(t, m, on("llm", "qwen4", 2, 0))
	if ok, _ := m.Release("llm", "", 1); !ok {
		t.Fatal("not released")
	}
	if s := state(m, "llm"); len(s.Leases) != 1 || s.Lease.PID != 2 {
		t.Fatalf("%+v", s)
	}
}

func TestUnloadFailureReleases(t *testing.T) {
	m, _, _ := composite(t)
	m.RunUnload = func(context.Context, []string, []string) error { return errors.New("server says no") }
	if _, err := m.Acquire(context.Background(), on("gpu0", "", 1, 0)); !errors.Is(err, ErrUnload) {
		t.Fatal(err)
	}
	if state(m, "gpu0").Busy {
		t.Fatal("lease kept although the memory was not freed")
	}
	for _, use := range []string{"a b", `x"}`} {
		if _, err := m.Acquire(context.Background(), on("llm", use, 1, 0)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", use, err)
		}
	}
}
