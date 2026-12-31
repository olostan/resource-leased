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

// Package telemetry records lease usage on the local machine: counters for
// Prometheus and a history file for summaries. Nothing is sent anywhere.
package telemetry

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/olostan/resource-leased/internal/lease"
)

const defaultMaxBytes = 10 << 20

// record is one line of the history file. Lease tokens are not stored.
type record struct {
	Time     time.Time `json:"time"`
	Type     string    `json:"type"`
	Resource string    `json:"resource"`
	Use      string    `json:"use,omitempty"`
	Owner    string    `json:"owner,omitempty"`
	Waited   float64   `json:"waited_seconds,omitempty"`
	Held     float64   `json:"held_seconds,omitempty"`
	Overrun  bool      `json:"overrun,omitempty"`
}

// Row summarizes one resource, use and owner.
type Row struct {
	Resource       string  `json:"resource"`
	Use            string  `json:"use,omitempty"`
	Owner          string  `json:"owner"`
	Leases         int     `json:"leases"`
	HeldSeconds    float64 `json:"held_seconds"` // of finished leases
	WaitSeconds    float64 `json:"wait_seconds"`
	MaxWaitSeconds float64 `json:"max_wait_seconds"`
	Overruns       int     `json:"overruns"`
	Reclaimed      int     `json:"reclaimed"`
	Rejected       int     `json:"rejected"`
	Abandoned      int     `json:"abandoned"`
}

// Stats is the reply of GET /v1/stats.
type Stats struct {
	Enabled bool      `json:"enabled"`
	Since   time.Time `json:"since"`
	Rows    []Row     `json:"rows"`
}

type key struct{ resource, event string }

// Collector is safe for concurrent use.
type Collector struct {
	mu       sync.Mutex
	path     string // "" keeps counters only
	maxBytes int64
	now      func() time.Time
	events   map[key]int
	held     map[string]float64
	waited   map[string]float64
}

// New returns a Collector writing history to path, if not empty.
func New(path string) *Collector {
	return &Collector{path: path, maxBytes: defaultMaxBytes, now: time.Now,
		events: map[key]int{}, held: map[string]float64{}, waited: map[string]float64{}}
}

// SetMaxMB sets the size at which the history file rotates.
func (c *Collector) SetMaxMB(mb int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.maxBytes = int64(mb) << 20
}

// SetPath changes where history is written.
func (c *Collector) SetPath(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.path = path
}

// Record counts an event. A history write failure is logged, never fatal:
// telemetry must not stop leasing.
func (c *Collector) Record(e lease.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	res := e.Lease.Resource
	c.events[key{res, e.Type}]++
	c.held[res] += e.HeldSeconds
	if e.Type == "acquire" {
		c.waited[res] += e.WaitedSeconds
	}
	if c.path == "" || e.Type == "queued" || e.Type == "renew" {
		return
	}
	err := c.append(record{Time: e.Time, Type: e.Type, Resource: res, Use: e.Lease.Use, Owner: e.Lease.Owner,
		Waited: e.WaitedSeconds, Held: e.HeldSeconds, Overrun: e.Overrun})
	if err != nil {
		log.Printf("usage history: %v", err)
	}
}

// append keeps at most two files: the current one and one rotated.
func (c *Collector) append(r record) error {
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	if fi, err := os.Stat(c.path); err == nil && fi.Size() >= c.maxBytes {
		if err := os.Rename(c.path, c.path+".1"); err != nil {
			return err
		}
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(c.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	return errors.Join(err, f.Close())
}

// Stats summarizes the history of the last since.
func (c *Collector) Stats(since time.Duration) (Stats, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := Stats{Enabled: c.path != "", Since: c.now().Add(-since), Rows: []Row{}}
	if !out.Enabled {
		return out, nil
	}
	rows := map[[3]string]*Row{}
	for _, path := range []string{c.path + ".1", c.path} {
		f, err := os.Open(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return out, err
		}
		lines := bufio.NewScanner(f)
		for lines.Scan() {
			var r record
			// Skip damaged lines, e.g. cut short by a crash.
			if json.Unmarshal(lines.Bytes(), &r) != nil || r.Time.Before(out.Since) {
				continue
			}
			k := [3]string{r.Resource, r.Use, r.Owner}
			row := rows[k]
			if row == nil {
				row = &Row{Resource: r.Resource, Use: r.Use, Owner: r.Owner}
				rows[k] = row
			}
			switch r.Type {
			case "acquire":
				row.Leases++
				row.WaitSeconds += r.Waited
				row.MaxWaitSeconds = max(row.MaxWaitSeconds, r.Waited)
			case "release", "reclaim":
				row.HeldSeconds += r.Held
				if r.Overrun {
					row.Overruns++
				}
				if r.Type == "reclaim" {
					row.Reclaimed++
				}
			case "rejected":
				row.Rejected++
			case "abandoned":
				row.Abandoned++
			}
		}
		if err := errors.Join(lines.Err(), f.Close()); err != nil {
			return out, err
		}
	}
	for _, r := range rows {
		out.Rows = append(out.Rows, *r)
	}
	sort.Slice(out.Rows, func(i, j int) bool {
		a, b := out.Rows[i], out.Rows[j]
		if a.Resource != b.Resource {
			return a.Resource < b.Resource
		}
		if a.HeldSeconds != b.HeldSeconds {
			return a.HeldSeconds > b.HeldSeconds
		}
		return a.Use+"\x00"+a.Owner < b.Use+"\x00"+b.Owner
	})
	return out, nil
}

// WriteMetrics writes Prometheus text format. Counters restart with the daemon.
// Owners and uses are left out to keep the number of series small.
func (c *Collector) WriteMetrics(w io.Writer, status []lease.Status) {
	c.mu.Lock()
	defer c.mu.Unlock()
	family := func(name, kind string, value func(lease.Status) float64) {
		fmt.Fprintf(w, "# TYPE rlease_%s %s\n", name, kind)
		for _, s := range status {
			fmt.Fprintf(w, "rlease_%s{resource=%q} %g\n", name, s.Name, value(s))
		}
	}
	family("busy", "gauge", func(s lease.Status) float64 {
		if s.Busy {
			return 1
		}
		return 0
	})
	family("leases_active", "gauge", func(s lease.Status) float64 { return float64(len(s.Leases)) })
	family("queue_length", "gauge", func(s lease.Status) float64 { return float64(s.Waiters) })
	family("held_seconds_total", "counter", func(s lease.Status) float64 { return c.held[s.Name] })
	family("wait_seconds_total", "counter", func(s lease.Status) float64 { return c.waited[s.Name] })
	fmt.Fprintln(w, "# TYPE rlease_events_total counter")
	for _, s := range status {
		for _, e := range []string{"acquire", "release", "reclaim", "queued", "rejected", "abandoned", "unload_failed"} {
			fmt.Fprintf(w, "rlease_events_total{resource=%q,event=%q} %d\n", s.Name, e, c.events[key{s.Name, e}])
		}
	}
}
