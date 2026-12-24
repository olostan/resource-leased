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
	"strings"
	"testing"
	"time"
)

func TestQueuePositionsNotifyAndEvents(t *testing.T) {
	m, _, _ := composite(t)
	var events []Event
	m.Observe = func(e Event) { events = append(events, e) }
	now := time.Unix(1000, 0)
	m.now = func() time.Time { return now }

	a := must(t, m, on("gpu0", "", 1, 0))
	first := async(context.Background(), m, on("gpu0", "", 2, time.Minute))
	queued(t, m, "gpu0", 1)

	seen := make(chan QueueEntry, 8)
	r := on("gpu0", "", 3, time.Minute)
	r.Notify = func(e QueueEntry) { seen <- e }
	second := async(context.Background(), m, r)
	if e := <-seen; e.Position != 2 || e.Blocker == nil || e.Blocker.ID != a.ID {
		t.Fatalf("%+v", e)
	}
	if q := m.Queue(); len(q) != 2 || q[0].PID != 2 || q[1].Position != 2 {
		t.Fatalf("%+v", q)
	}

	now = now.Add(2 * time.Minute) // past the one-minute ETA
	m.Release("gpu0", a.ID, 0)
	got := <-first
	if e := <-seen; e.Position != 1 || e.Blocker.ID != got.lease.ID {
		t.Fatalf("%+v", e)
	}
	m.Release("gpu0", got.lease.ID, 0)
	if o := <-second; o.err != nil {
		t.Fatal(o.err)
	}
	refused(t, m, on("gpu0", "", 4, 0))
	refused(t, m, on("gpu0", "", 4, time.Millisecond))

	m.mu.Lock()
	defer m.mu.Unlock()
	var types []string
	for _, e := range events {
		types = append(types, e.Type)
		switch {
		case e.Type == "release" && e.Lease.ID == a.ID && (e.HeldSeconds != 120 || !e.Overrun):
			t.Errorf("release: %+v", e)
		case e.Type == "acquire" && e.Lease.PID == 2 && e.WaitedSeconds != 120:
			t.Errorf("acquire: %+v", e)
		}
	}
	want := "acquire queued queued release acquire release acquire rejected queued abandoned"
	if gotTypes := strings.Join(types, " "); gotTypes != want {
		t.Fatal(gotTypes)
	}
}
