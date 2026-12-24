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

func TestPriority(t *testing.T) {
	m, _, _ := composite(t)
	a := must(t, m, on("llm", "qwen4", 1, 0))
	with := func(p Priority, pid int, use string) Request {
		r := on("llm", use, pid, time.Minute)
		r.Priority = p
		return r
	}
	low := async(context.Background(), m, with(Low, 2, "a"))
	queued(t, m, "llm", 1)
	normal := async(context.Background(), m, with(Normal, 3, "b"))
	queued(t, m, "llm", 2)
	high := async(context.Background(), m, with(High, 4, "c"))
	queued(t, m, "llm", 3)
	later := async(context.Background(), m, with(High, 5, "d"))
	queued(t, m, "llm", 4)
	var order []int
	for _, q := range m.Queue() {
		order = append(order, q.PID)
	}
	if want := []int{4, 5, 3, 2}; !slices.Equal(order, want) {
		t.Fatal(order)
	}
	// Priority never preempts the holder; it only decides who is next.
	pending(t, high)
	// Equal priority is still first come: this joiner is behind 4 and 5.
	refused(t, m, with(High, 6, "qwen4").noWait())
	id := a.ID
	for _, next := range []<-chan outcome{high, later, normal, low} {
		m.Release("llm", id, 0)
		o := <-next
		if o.err != nil {
			t.Fatal(o.err)
		}
		id = o.lease.ID
	}
}

func TestHighPriorityJoinsPastLowerWaiters(t *testing.T) {
	m, _, _ := composite(t)
	must(t, m, on("llm", "qwen4", 1, 0))
	other := on("llm", "qwen3", 2, time.Minute)
	other.Priority = Low
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := async(ctx, m, other)
	queued(t, m, "llm", 1)
	must(t, m, on("llm", "qwen4", 3, 0)) // normal outranks the low waiter
	cancel()
	<-done
}

func TestReload(t *testing.T) {
	m, _, _ := composite(t)
	parse := func(y string) *config.Config {
		c, err := config.Parse([]byte(y))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	a := must(t, m, on("llm", "qwen4", 1, 0))
	waiting := async(context.Background(), m, on("other", "", 2, 0))
	held := <-waiting

	for name, y := range map[string]string{
		"removed held":    "resources: {gpu0: {}, gpu1: {}, other: {}}",
		"changed members": "resources: {gpu0: {}, gpu1: {}, other: {}, llm: {requires: [gpu0]}}",
	} {
		if err := m.Reload(parse(y)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
		if state(m, "gpu1").Lease == nil {
			t.Fatal("a refused reload changed something")
		}
	}
	m.Release("other", held.lease.ID, 0)

	c := parse("default_ttl: 2h\nresources: {gpu0: {}, gpu1: {}, new: {}, llm: {requires: [gpu1, gpu0], endpoint: 'http://h:1'}}")
	if err := m.Reload(c); err != nil {
		t.Fatal(err)
	}
	if s := state(m, "llm"); s.Lease == nil || s.Lease.ID != a.ID || s.Endpoint != "http://h:1" || s.Shared {
		t.Fatalf("%+v", s)
	}
	refused(t, m, on("gpu0", "", 3, 0))
	r := on("new", "", 3, 0)
	r.TTL = 0
	if l := must(t, m, r); l.RemainingSeconds != 7200 {
		t.Fatal(l.RemainingSeconds)
	}
	if ok, err := m.Release("llm", a.ID, 0); !ok || err != nil {
		t.Fatal(ok, err)
	}
}

func (r Request) noWait() Request { r.Wait = 0; return r }
