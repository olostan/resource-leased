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

package telemetry

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/olostan/resource-leased/internal/lease"
)

func event(typ string, at time.Time, held, waited float64) lease.Event {
	return lease.Event{Type: typ, Time: at, HeldSeconds: held, WaitedSeconds: waited,
		Lease: lease.Lease{ID: "secret-token", Resource: "gpu0", Owner: "me"}}
}

func TestStatsMetricsAndRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "history.jsonl")
	c := New(path)
	now := time.Unix(100000, 0)
	c.now = func() time.Time { return now }

	c.Record(event("acquire", now.Add(-48*time.Hour), 0, 0)) // too old
	c.Record(event("acquire", now, 0, 5))
	c.maxBytes = 1 // rotate before every further line
	c.Record(event("release", now, 60, 0))

	st, err := c.Stats(time.Hour)
	if err != nil || len(st.Rows) != 1 {
		t.Fatalf("%+v %v", st, err)
	}
	// The acquire was rotated to .1 and must still be counted.
	if r := st.Rows[0]; r.Leases != 1 || r.HeldSeconds != 60 || r.MaxWaitSeconds != 5 {
		t.Fatalf("%+v", r)
	}
	for _, p := range []string{path, path + ".1"} {
		data, err := os.ReadFile(p)
		if err != nil || strings.Contains(string(data), "secret-token") {
			t.Fatalf("%s %q %v", p, data, err)
		}
		if fi, _ := os.Stat(p); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
			t.Error("history must be private")
		}
	}

	var b strings.Builder
	c.WriteMetrics(&b, []lease.Status{{Name: "gpu0", Busy: true, Waiters: 2}})
	for _, want := range []string{
		`rlease_busy{resource="gpu0"} 1`, `rlease_queue_length{resource="gpu0"} 2`,
		`rlease_held_seconds_total{resource="gpu0"} 60`, `rlease_events_total{resource="gpu0",event="acquire"} 2`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %s in\n%s", want, b.String())
		}
	}
}

func TestDisabledHistory(t *testing.T) {
	c := New("")
	c.Record(event("acquire", time.Now(), 0, 0))
	if st, err := c.Stats(time.Hour); err != nil || st.Enabled || len(st.Rows) != 0 {
		t.Fatalf("%+v %v", st, err)
	}
}
