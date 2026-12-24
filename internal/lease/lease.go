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

// Package lease implements the in-memory lease table, FIFO waiter queues and
// reclamation of leases whose owner process has died.
package lease

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/olostan/resource-leased/internal/config"
	"github.com/olostan/resource-leased/internal/proc"
)

var (
	ErrUnknownResource = errors.New("unknown resource")
	ErrInvalid         = errors.New("invalid request")
	ErrNotHolder       = errors.New("caller does not hold this lease")
)

// BusyError is returned when the resource stays held by someone else.
type BusyError struct {
	Holder  Lease
	Waiters int
}

func (e *BusyError) Error() string {
	return fmt.Sprintf("%s is busy (held by %q, pid %d)", e.Holder.Resource, e.Holder.Owner, e.Holder.PID)
}

// Prober reports the start time of a live process, or proc.ErrDead.
type Prober interface {
	StartTime(pid int) (uint64, error)
}

// Lease is a snapshot of a held lease.
type Lease struct {
	ID               string    `json:"lease_id"`
	Resource         string    `json:"resource"`
	Owner            string    `json:"owner"`
	PID              int       `json:"pid,omitempty"`
	Bound            string    `json:"bound"` // "pid", "connection" or "pid+connection"
	StartedAt        time.Time `json:"started_at"`
	ExpiresAt        time.Time `json:"expires_at"` // advisory
	RemainingSeconds int64     `json:"remaining_seconds"`

	// Done is closed when the lease ends for any reason.
	Done <-chan struct{} `json:"-"`
}

// Request asks for a lease.
type Request struct {
	Resource string
	Owner    string
	PID      int           // 0 is allowed only when Hold is set
	Hold     bool          // the caller ties the lease to a connection
	TTL      time.Duration // 0 means the configured default
	Wait     time.Duration // 0 means do not wait
}

// Event describes a state change.
type Event struct {
	Type  string    `json:"type"` // acquire, renew, release, reclaim
	Time  time.Time `json:"time"`
	Lease Lease     `json:"lease"`
}

// Status describes one resource.
type Status struct {
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Aliases     []string          `json:"aliases,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	Busy        bool              `json:"busy"`
	Lease       *Lease            `json:"lease,omitempty"`
	Waiters     int               `json:"waiters"`
}

type held struct {
	Lease
	start uint64
	done  chan struct{}
}

type waiter struct {
	req    Request
	start  uint64
	result chan result // buffered; receives at most once
}

type result struct {
	lease Lease
	err   error
}

type resource struct {
	name   string
	cfg    config.Resource
	holder *held
	queue  []*waiter
}

// Manager is safe for concurrent use.
type Manager struct {
	mu         sync.Mutex
	resources  map[string]*resource // by canonical name
	aliases    map[string]string
	defaultTTL time.Duration
	prober     Prober
	now        func() time.Time
	subs       map[chan Event]struct{}
}

// NewManager builds a Manager for the configured resources.
func NewManager(c *config.Config, p Prober) *Manager {
	m := &Manager{
		resources:  map[string]*resource{},
		aliases:    map[string]string{},
		defaultTTL: c.DefaultTTL,
		prober:     p,
		now:        time.Now,
		subs:       map[chan Event]struct{}{},
	}
	for name, rc := range c.Resources {
		m.resources[name] = &resource{name: name, cfg: rc}
		for _, a := range rc.Aliases {
			m.aliases[a] = name
		}
	}
	return m
}

func (m *Manager) lookup(name string) (*resource, error) {
	if c, ok := m.aliases[name]; ok {
		name = c
	}
	if r, ok := m.resources[name]; ok {
		return r, nil
	}
	return nil, fmt.Errorf("%w %q", ErrUnknownResource, name)
}

// Env returns the environment hints of a resource.
func (m *Manager) Env(name string) map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, err := m.lookup(name); err == nil {
		return r.cfg.Env
	}
	return nil
}

// Acquire takes the resource, waiting up to req.Wait in FIFO order. If ctx is
// cancelled the request is withdrawn and no lease is retained.
func (m *Manager) Acquire(ctx context.Context, req Request) (Lease, error) {
	if req.TTL == 0 {
		req.TTL = m.defaultTTL
	}
	if req.TTL < 0 || req.Wait < 0 || req.PID < 0 {
		return Lease{}, fmt.Errorf("%w: ttl, wait and pid must not be negative", ErrInvalid)
	}
	if req.PID == 0 && !req.Hold {
		return Lease{}, fmt.Errorf("%w: need a pid or hold_connection", ErrInvalid)
	}
	var start uint64
	if req.PID > 0 {
		var err error
		if start, err = m.prober.StartTime(req.PID); err != nil {
			return Lease{}, fmt.Errorf("%w: pid %d: %v", ErrInvalid, req.PID, err)
		}
	}

	m.mu.Lock()
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return Lease{}, err
	}
	r, err := m.lookup(req.Resource)
	if err != nil {
		m.mu.Unlock()
		return Lease{}, err
	}
	m.reap(r) // do not report busy because of a holder that already died
	if r.holder == nil {
		l := m.grant(r, req, start)
		m.mu.Unlock()
		return l, nil
	}
	if req.Wait == 0 {
		err := m.busy(r)
		m.mu.Unlock()
		return Lease{}, err
	}
	w := &waiter{req: req, start: start, result: make(chan result, 1)}
	r.queue = append(r.queue, w)
	m.mu.Unlock()

	timer := time.NewTimer(req.Wait)
	defer timer.Stop()
	select {
	case res := <-w.result:
		if ctx.Err() == nil {
			return res.lease, res.err
		}
		w.result <- res // handled below as a cancellation
	case <-ctx.Done():
	case <-timer.C:
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	select {
	case res := <-w.result: // granted while we were giving up
		if ctx.Err() == nil {
			return res.lease, res.err
		}
		if res.err == nil && r.holder != nil && r.holder.ID == res.lease.ID {
			m.end(r, "release")
		}
		return Lease{}, ctx.Err()
	default:
	}
	for i, q := range r.queue {
		if q == w {
			r.queue = append(r.queue[:i], r.queue[i+1:]...)
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return Lease{}, err
	}
	return Lease{}, m.busy(r)
}

// Release ends the lease identified by id or, if id is empty, the lease on the
// resource owned by pid. It is idempotent: false means there was nothing of the
// caller's to release.
func (m *Manager) Release(name, id string, pid int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.owned(name, id, pid)
	if errors.Is(err, ErrNotHolder) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	m.end(r, "release")
	return true, nil
}

// Renew sets the expected release time to now+ttl.
func (m *Manager) Renew(name, id string, pid int, ttl time.Duration) (Lease, error) {
	if ttl == 0 {
		ttl = m.defaultTTL
	}
	if ttl < 0 {
		return Lease{}, fmt.Errorf("%w: ttl must not be negative", ErrInvalid)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.owned(name, id, pid)
	if err != nil {
		return Lease{}, err
	}
	r.holder.ExpiresAt = m.now().Add(ttl)
	l := m.snapshot(r.holder)
	m.publish("renew", l)
	return l, nil
}

// Sweep reclaims leases of dead processes and drops dead waiters.
func (m *Manager) Sweep() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.resources {
		live := r.queue[:0]
		for _, w := range r.queue {
			if m.dead(w.req.PID, w.start) {
				w.result <- result{err: fmt.Errorf("%w: pid %d exited while waiting", ErrInvalid, w.req.PID)}
				continue
			}
			live = append(live, w)
		}
		r.queue = live
		m.reap(r)
	}
}

// Run sweeps every interval until ctx is cancelled.
func (m *Manager) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Sweep()
		}
	}
}

// Status lists all resources sorted by name.
func (m *Manager) Status() []Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Status, 0, len(m.resources))
	for _, r := range m.resources {
		m.reap(r)
		s := Status{Name: r.name, Description: r.cfg.Description, Aliases: r.cfg.Aliases, Env: r.cfg.Env, Waiters: len(r.queue)}
		if r.holder != nil {
			l := m.snapshot(r.holder)
			s.Busy, s.Lease = true, &l
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Subscribe returns an event channel and a function that unsubscribes. Events
// are dropped for subscribers that fall behind.
func (m *Manager) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 64)
	m.mu.Lock()
	m.subs[ch] = struct{}{}
	m.mu.Unlock()
	return ch, func() {
		m.mu.Lock()
		delete(m.subs, ch)
		m.mu.Unlock()
	}
}

// The methods below require m.mu.

func (m *Manager) owned(name, id string, pid int) (*resource, error) {
	r, err := m.lookup(name)
	if err != nil {
		return nil, err
	}
	if id == "" && pid <= 0 {
		return nil, fmt.Errorf("%w: need a token or a pid", ErrInvalid)
	}
	h := r.holder
	switch {
	case h == nil:
		return nil, ErrNotHolder
	case id != "":
		if h.ID != id {
			return nil, ErrNotHolder
		}
	case h.PID != pid:
		return nil, ErrNotHolder
	default:
		// Same PID number; make sure it is the same process.
		if s, err := m.prober.StartTime(pid); errors.Is(err, proc.ErrDead) || (err == nil && s != h.start) {
			return nil, ErrNotHolder
		}
	}
	return r, nil
}

func (m *Manager) dead(pid int, start uint64) bool {
	if pid == 0 {
		return false
	}
	s, err := m.prober.StartTime(pid)
	if err != nil {
		return errors.Is(err, proc.ErrDead)
	}
	return s != start
}

func (m *Manager) reap(r *resource) {
	if h := r.holder; h != nil && m.dead(h.PID, h.start) {
		m.end(r, "reclaim")
	}
}

func (m *Manager) grant(r *resource, req Request, start uint64) Lease {
	bound := "pid"
	switch {
	case req.Hold && req.PID > 0:
		bound = "pid+connection"
	case req.Hold:
		bound = "connection"
	}
	now := m.now()
	done := make(chan struct{})
	r.holder = &held{
		Lease: Lease{
			ID: newID(), Resource: r.name, Owner: req.Owner, PID: req.PID, Bound: bound,
			StartedAt: now, ExpiresAt: now.Add(req.TTL), Done: done,
		},
		start: start,
		done:  done,
	}
	l := m.snapshot(r.holder)
	m.publish("acquire", l)
	return l
}

// end removes the holder and hands the resource to the next live waiter.
func (m *Manager) end(r *resource, reason string) {
	h := r.holder
	r.holder = nil
	close(h.done)
	m.publish(reason, m.snapshot(h))
	for len(r.queue) > 0 {
		w := r.queue[0]
		r.queue = r.queue[1:]
		if m.dead(w.req.PID, w.start) {
			w.result <- result{err: fmt.Errorf("%w: pid %d exited while waiting", ErrInvalid, w.req.PID)}
			continue
		}
		w.result <- result{lease: m.grant(r, w.req, w.start)}
		return
	}
}

func (m *Manager) busy(r *resource) error {
	return &BusyError{Holder: m.snapshot(r.holder), Waiters: len(r.queue)}
}

func (m *Manager) snapshot(h *held) Lease {
	l := h.Lease
	l.RemainingSeconds = int64(l.ExpiresAt.Sub(m.now()).Round(time.Second) / time.Second)
	return l
}

func (m *Manager) publish(typ string, l Lease) {
	log.Printf("%s resource=%s lease=%s owner=%q pid=%d", typ, l.Resource, l.ID, l.Owner, l.PID)
	e := Event{Type: typ, Time: m.now(), Lease: l}
	for ch := range m.subs {
		select {
		case ch <- e:
		default:
		}
	}
}

func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // no entropy: tokens cannot be issued safely
	}
	return hex.EncodeToString(b[:])
}
