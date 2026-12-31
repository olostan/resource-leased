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
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/olostan/resource-leased/internal/config"
	"github.com/olostan/resource-leased/internal/proc"
)

var (
	ErrUnknownResource = errors.New("unknown resource")
	ErrInvalid         = errors.New("invalid request")
	ErrNotHolder       = errors.New("caller does not hold this lease")
	ErrUnload          = errors.New("unload command failed")
)

var validUse = regexp.MustCompile(`^[A-Za-z0-9._:/+-]{0,128}$`)

// Priority orders the queue. It never takes a lease away from its holder.
type Priority int

const (
	Low    Priority = -1
	Normal Priority = 0
	High   Priority = 1
)

var priorityNames = map[Priority]string{Low: "low", Normal: "normal", High: "high"}

func (p Priority) String() string { return priorityNames[p] }

// ParsePriority accepts "low", "normal", "high" or "" (normal).
func ParsePriority(s string) (Priority, error) {
	if s == "" {
		return Normal, nil
	}
	for p, name := range priorityNames {
		if name == s {
			return p, nil
		}
	}
	return Normal, fmt.Errorf("%w: priority must be low, normal or high, got %q", ErrInvalid, s)
}

// BusyError is returned when the resource stays unavailable.
type BusyError struct {
	Resource string // what was asked for
	Holder   Lease  // the blocking lease expected to last longest
	Holders  int    // number of blocking leases
	Waiters  int    // requests queued for any of the same resources
}

func (e *BusyError) Error() string {
	h := e.Holder
	what := h.Resource
	if h.Use != "" {
		what += " use=" + h.Use
	}
	more := ""
	if e.Holders > 1 {
		more = fmt.Sprintf(" and %d more", e.Holders-1)
	}
	return fmt.Sprintf("%s is busy (%s held by %q, pid %d%s)", e.Resource, what, h.Owner, h.PID, more)
}

// Prober reports the start time of a live process, or proc.ErrDead.
type Prober interface {
	StartTime(pid int) (uint64, error)
}

// Lease is a snapshot of a held lease.
type Lease struct {
	ID               string    `json:"lease_id"`
	Resource         string    `json:"resource"`
	Use              string    `json:"use,omitempty"`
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
	Use      string // what it is for; requests for a shared resource with equal use coexist
	Owner    string
	PID      int           // 0 is allowed only when Hold is set
	Hold     bool          // the caller ties the lease to a connection
	TTL      time.Duration // 0 means the configured default
	Wait     time.Duration // 0 means do not wait
	Priority Priority      // higher goes ahead in the queue

	// Notify, if set, is called from Acquire's goroutine when the request is
	// queued and each time its position changes.
	Notify func(QueueEntry)
}

// Event describes a state change. Events about requests that hold nothing
// (queued, rejected, abandoned, unload_failed) have an empty lease_id.
type Event struct {
	Type          string    `json:"type"` // acquire, renew, release, reclaim, queued, rejected, abandoned, unload_failed
	Time          time.Time `json:"time"`
	Lease         Lease     `json:"lease"`
	WaitedSeconds float64   `json:"waited_seconds,omitempty"` // acquire, abandoned
	HeldSeconds   float64   `json:"held_seconds,omitempty"`   // release, reclaim
	Overrun       bool      `json:"overrun,omitempty"`        // held past its ETA
}

// QueueEntry describes a waiting request.
type QueueEntry struct {
	Position       int    `json:"position"` // 1 is next among requests for the same hardware
	Resource       string `json:"resource"`
	Use            string `json:"use,omitempty"`
	Owner          string `json:"owner"`
	PID            int    `json:"pid,omitempty"`
	Priority       string `json:"priority"`
	WaitingSeconds int64  `json:"waiting_seconds"`

	// Blocker is the lease being waited for, set only for Request.Notify.
	Blocker *Lease `json:"-"`
}

// Status describes one resource. Busy means an exclusive request would be
// blocked, whether by a lease on it or on something sharing its hardware.
type Status struct {
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Aliases     []string          `json:"aliases,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	Endpoint    string            `json:"endpoint,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
	Requires    []string          `json:"requires,omitempty"`
	Shared      bool              `json:"shared,omitempty"`
	Busy        bool              `json:"busy"`
	Lease       *Lease            `json:"lease,omitempty"`  // the one expected to last longest
	Leases      []Lease           `json:"leases,omitempty"` // all of them, oldest first
	Waiters     int               `json:"waiters"`
}

type held struct {
	Lease
	members []string
	start   uint64
	done    chan struct{}
}

type waiter struct {
	req     Request
	members []string
	start   uint64
	result  chan result // buffered; receives at most once

	queuedAt time.Time
	position int
	moved    chan struct{} // buffered; signals a position change
}

type result struct {
	lease Lease
	err   error
}

type resource struct {
	name    string
	cfg     config.Resource
	members []string // the hardware it occupies: Requires, or itself
}

// Manager is safe for concurrent use.
type Manager struct {
	// RunUnload runs a resource's unload command. Set before use.
	RunUnload func(ctx context.Context, argv, env []string) error
	// Observe, if set, sees every event. It is called with the manager locked,
	// so it must be quick and must not call back. Set before use.
	Observe func(Event)

	mu            sync.Mutex
	resources     map[string]*resource // by canonical name
	aliases       map[string]string
	held          []*held   // oldest first
	queue         []*waiter // one FIFO for all resources
	defaultTTL    time.Duration
	interval      time.Duration // between sweeps
	unloadTimeout time.Duration
	prober        Prober
	now           func() time.Time
	subs          map[chan Event]struct{}
}

// NewManager builds a Manager for the configured resources.
func NewManager(c *config.Config, p Prober) *Manager {
	m := &Manager{
		RunUnload: execUnload,
		prober:    p,
		now:       time.Now,
		subs:      map[chan Event]struct{}{},
	}
	m.apply(c)
	return m
}

// apply installs a configuration. Callers other than NewManager hold m.mu.
func (m *Manager) apply(c *config.Config) {
	m.defaultTTL, m.interval = c.DefaultTTL, c.SweepInterval
	m.unloadTimeout = c.UnloadTimeout
	m.resources, m.aliases = map[string]*resource{}, map[string]string{}
	for name, rc := range c.Resources {
		m.resources[name] = &resource{name: name, cfg: rc, members: membersOf(name, rc)}
		for _, a := range rc.Aliases {
			m.aliases[a] = name
		}
	}
}

func membersOf(name string, rc config.Resource) []string {
	if len(rc.Requires) == 0 {
		return []string{name}
	}
	return rc.Requires
}

// Reload replaces the resources and timings, keeping leases and the queue. It
// changes nothing if a resource that is held or waited for would disappear or
// cover different hardware.
func (m *Manager) Reload(c *config.Config) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reap()
	m.schedule()
	check := func(name string, members []string) error {
		rc, ok := c.Resources[name]
		if ok {
			a, b := slices.Clone(members), slices.Clone(membersOf(name, rc))
			slices.Sort(a)
			slices.Sort(b)
			ok = slices.Equal(a, b)
		}
		if !ok {
			return fmt.Errorf("%w: %q is held or waited for, so it cannot be removed or have its requires changed", ErrInvalid, name)
		}
		return nil
	}
	for _, h := range m.held {
		if err := check(h.Resource, h.members); err != nil {
			return err
		}
	}
	for _, w := range m.queue {
		if err := check(w.req.Resource, w.members); err != nil {
			return err
		}
	}
	m.apply(c)
	m.schedule() // e.g. shared_by was added
	return nil
}

func execUnload(ctx context.Context, argv, env []string) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), env...)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (m *Manager) lookup(name string) (*resource, error) {
	if c, ok := m.aliases[name]; ok {
		name = c
	}
	if r, ok := m.resources[name]; ok {
		return r, nil
	}
	names := make([]string, 0, len(m.resources))
	for n := range m.resources {
		names = append(names, n)
	}
	sort.Strings(names)
	return nil, fmt.Errorf("%w %q (available: %s)", ErrUnknownResource, name, strings.Join(names, ", "))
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

// Acquire takes the resource, waiting up to req.Wait, first come first served
// within a priority. If ctx is
// cancelled the request is withdrawn and no lease is retained.
func (m *Manager) Acquire(ctx context.Context, req Request) (Lease, error) {
	l, err := m.reserve(ctx, req)
	if err != nil {
		return Lease{}, err
	}
	// The lease is already held, so nobody else can load anything meanwhile.
	if err := m.unload(ctx, l.Resource); err != nil {
		m.mu.Lock()
		m.publish(Event{Type: "unload_failed", Lease: Lease{Resource: l.Resource, Use: l.Use, Owner: l.Owner, PID: l.PID}})
		m.mu.Unlock()
		m.Release(l.Resource, l.ID, 0)
		if ctx.Err() != nil {
			return Lease{}, ctx.Err()
		}
		return Lease{}, err
	}
	return l, nil
}

// unload runs the unload command of every composite that shares hardware with
// name, other than name itself.
func (m *Manager) unload(ctx context.Context, name string) error {
	type job struct {
		composite string
		argv      []string
	}
	var jobs []job
	m.mu.Lock()
	timeout := m.unloadTimeout
	var taken []string
	if r, ok := m.resources[name]; ok {
		taken = r.members
	}
	for _, r := range m.resources {
		if r.name != name && len(r.cfg.Unload) > 0 && overlaps(r.members, taken) {
			jobs = append(jobs, job{r.name, r.cfg.Unload})
		}
	}
	m.mu.Unlock()
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].composite < jobs[j].composite })
	for _, j := range jobs {
		c, cancel := context.WithTimeout(ctx, timeout)
		err := m.RunUnload(c, j.argv, []string{"RLEASE_RESOURCE=" + name, "RLEASE_COMPOSITE=" + j.composite})
		cancel()
		if err != nil {
			log.Printf("unload %s for %s failed: %v", j.composite, name, err)
			return fmt.Errorf("%w (%s): %v", ErrUnload, j.composite, err)
		}
	}
	return nil
}

func (m *Manager) reserve(ctx context.Context, req Request) (Lease, error) {
	if req.TTL < 0 || req.Wait < 0 || req.PID < 0 {
		return Lease{}, fmt.Errorf("%w: ttl, wait and pid must not be negative", ErrInvalid)
	}
	if req.PID == 0 && !req.Hold {
		return Lease{}, fmt.Errorf("%w: need a pid or hold_connection", ErrInvalid)
	}
	if !validUse.MatchString(req.Use) {
		return Lease{}, fmt.Errorf("%w: use must be at most 128 of A-Z a-z 0-9 . _ : / + -", ErrInvalid)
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
	req.Resource = r.name
	if req.TTL == 0 {
		req.TTL = m.defaultTTL
	}
	m.reap() // do not report busy because of holders that already died
	w := &waiter{req: req, members: r.members, start: start, result: make(chan result, 1),
		queuedAt: m.now(), moved: make(chan struct{}, 1)}
	// Behind everyone of the same or higher priority.
	at := slices.IndexFunc(m.queue, func(q *waiter) bool { return q.req.Priority < req.Priority })
	if at < 0 {
		at = len(m.queue)
	}
	m.queue = slices.Insert(m.queue, at, w)
	m.schedule()
	select {
	case res := <-w.result:
		m.mu.Unlock()
		return res.lease, res.err
	default:
	}
	if req.Wait == 0 {
		err := m.busy(w)
		m.publish(Event{Type: "rejected", Lease: w.pending()})
		m.withdraw(w)
		m.mu.Unlock()
		return Lease{}, err
	}
	m.publish(Event{Type: "queued", Lease: w.pending()})
	m.mu.Unlock()

	timer := time.NewTimer(req.Wait)
	defer timer.Stop()
wait:
	for {
		select {
		case res := <-w.result:
			if ctx.Err() == nil {
				return res.lease, res.err
			}
			w.result <- res // handled below as a cancellation
			break wait
		case <-w.moved:
			m.notify(w)
		case <-ctx.Done():
			break wait
		case <-timer.C:
			break wait
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	select {
	case res := <-w.result: // granted while we were giving up
		if ctx.Err() == nil {
			return res.lease, res.err
		}
		if res.err == nil {
			if h := m.find(res.lease.ID); h != nil {
				m.end(h, "release")
				m.schedule()
			}
		}
		return Lease{}, ctx.Err()
	default:
	}
	busy := m.busy(w)
	m.abandon(w)
	m.withdraw(w)
	if err := ctx.Err(); err != nil {
		return Lease{}, err
	}
	return Lease{}, busy
}

// Release ends the lease with the given id or, if id is empty, every lease on
// the resource owned by pid. It is idempotent: false means there was nothing
// of the caller's to release.
func (m *Manager) Release(name, id string, pid int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mine, err := m.owned(name, id, pid)
	if errors.Is(err, ErrNotHolder) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, h := range mine {
		m.end(h, "release")
	}
	m.schedule()
	return true, nil
}

// Renew sets the expected release time of the caller's leases to now+ttl.
func (m *Manager) Renew(name, id string, pid int, ttl time.Duration) (Lease, error) {
	if ttl < 0 {
		return Lease{}, fmt.Errorf("%w: ttl must not be negative", ErrInvalid)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if ttl == 0 {
		ttl = m.defaultTTL
	}
	mine, err := m.owned(name, id, pid)
	if err != nil {
		return Lease{}, err
	}
	var l Lease
	for _, h := range mine {
		h.ExpiresAt = m.now().Add(ttl)
		l = m.snapshot(h)
		m.publish(Event{Type: "renew", Lease: l})
	}
	return l, nil
}

// Sweep reclaims leases of dead processes and drops dead waiters.
func (m *Manager) Sweep() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reap()
	m.schedule()
}

// Run sweeps at the configured interval until ctx is cancelled.
func (m *Manager) Run(ctx context.Context) {
	for {
		m.mu.Lock()
		interval := m.interval
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
			m.Sweep()
		}
	}
}

// Status lists all resources sorted by name.
func (m *Manager) Status() []Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reap()
	m.schedule()
	out := make([]Status, 0, len(m.resources))
	for _, r := range m.resources {
		s := Status{Name: r.name, Description: r.cfg.Description, Aliases: r.cfg.Aliases, Env: r.cfg.Env,
			Endpoint: r.cfg.Endpoint, Labels: r.cfg.Labels,
			Requires: r.cfg.Requires, Shared: r.cfg.SharedBy != ""}
		for _, h := range m.held {
			if !overlaps(h.members, r.members) {
				continue
			}
			l := m.snapshot(h)
			s.Leases = append(s.Leases, l)
			if s.Lease == nil || l.ExpiresAt.After(s.Lease.ExpiresAt) {
				s.Busy, s.Lease = true, &l
			}
		}
		for _, w := range m.queue {
			if overlaps(w.members, r.members) {
				s.Waiters++
			}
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

// schedule grants every waiter that can run now. A waiter that cannot reserves
// its hardware, so later arrivals (including ones that could have shared the
// current lease) do not overtake and starve it.
func (m *Manager) schedule() {
	var reserved []string
	rest := m.queue[:0]
	for _, w := range m.queue {
		switch {
		case m.dead(w.req.PID, w.start):
			m.abandon(w)
			w.result <- result{err: fmt.Errorf("%w: pid %d exited while waiting", ErrInvalid, w.req.PID)}
		case !overlaps(w.members, reserved) && len(m.blockers(w)) == 0:
			w.result <- result{lease: m.grant(w)}
		default:
			reserved = append(reserved, w.members...)
			rest = append(rest, w)
		}
	}
	m.queue = rest
	for i, w := range m.queue {
		pos := 1
		for _, earlier := range m.queue[:i] {
			if overlaps(earlier.members, w.members) {
				pos++
			}
		}
		if pos != w.position {
			w.position = pos
			select {
			case w.moved <- struct{}{}:
			default:
			}
		}
	}
}

// blockers returns the held leases that are incompatible with w.
func (m *Manager) blockers(w *waiter) []*held {
	shared := m.resources[w.req.Resource].cfg.SharedBy != "" && w.req.Use != ""
	var out []*held
	for _, h := range m.held {
		if overlaps(h.members, w.members) && !(shared && h.Resource == w.req.Resource && h.Use == w.req.Use) {
			out = append(out, h)
		}
	}
	return out
}

// busy explains why w is waiting. If no lease blocks it directly, it is queued
// behind an earlier waiter, and that one's blockers are reported.
func (m *Manager) busy(w *waiter) *BusyError {
	blocking := m.blockers(w)
	for i := 0; len(blocking) == 0 && i < len(m.queue); i++ {
		blocking = m.blockers(m.queue[i])
	}
	e := &BusyError{Resource: w.req.Resource, Holders: len(blocking)}
	for _, h := range blocking {
		if l := m.snapshot(h); e.Holder.ID == "" || l.ExpiresAt.After(e.Holder.ExpiresAt) {
			e.Holder = l
		}
	}
	for _, q := range m.queue {
		if q != w && overlaps(q.members, w.members) {
			e.Waiters++
		}
	}
	return e
}

func (m *Manager) withdraw(w *waiter) {
	m.queue = slices.DeleteFunc(m.queue, func(q *waiter) bool { return q == w })
	m.schedule() // it may have been holding others back
}

func (m *Manager) find(id string) *held {
	for _, h := range m.held {
		if h.ID == id {
			return h
		}
	}
	return nil
}

func (m *Manager) owned(name, id string, pid int) ([]*held, error) {
	r, err := m.lookup(name)
	if err != nil {
		return nil, err
	}
	if id == "" && pid <= 0 {
		return nil, fmt.Errorf("%w: need a token or a pid", ErrInvalid)
	}
	var out []*held
	for _, h := range m.held {
		switch {
		case h.Resource != r.name:
		case id != "":
			if h.ID == id {
				out = append(out, h)
			}
		case h.PID == pid:
			// Same PID number; make sure it is the same process.
			if s, err := m.prober.StartTime(pid); !errors.Is(err, proc.ErrDead) && (err != nil || s == h.start) {
				out = append(out, h)
			}
		}
	}
	if len(out) == 0 {
		return nil, ErrNotHolder
	}
	return out, nil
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

func (m *Manager) reap() {
	for _, h := range slices.Clone(m.held) {
		if m.dead(h.PID, h.start) {
			m.end(h, "reclaim")
		}
	}
}

func (m *Manager) grant(w *waiter) Lease {
	bound := "pid"
	switch {
	case w.req.Hold && w.req.PID > 0:
		bound = "pid+connection"
	case w.req.Hold:
		bound = "connection"
	}
	now := m.now()
	done := make(chan struct{})
	h := &held{
		Lease: Lease{
			ID: newID(), Resource: w.req.Resource, Use: w.req.Use, Owner: w.req.Owner, PID: w.req.PID,
			Bound: bound, StartedAt: now, ExpiresAt: now.Add(w.req.TTL), Done: done,
		},
		members: w.members,
		start:   w.start,
		done:    done,
	}
	m.held = append(m.held, h)
	l := m.snapshot(h)
	m.publish(Event{Type: "acquire", Lease: l, WaitedSeconds: now.Sub(w.queuedAt).Seconds()})
	return l
}

// end removes a lease. The caller must call schedule afterwards.
func (m *Manager) end(h *held, reason string) {
	m.held = slices.DeleteFunc(m.held, func(x *held) bool { return x == h })
	close(h.done)
	now := m.now()
	m.publish(Event{Type: reason, Lease: m.snapshot(h),
		HeldSeconds: now.Sub(h.StartedAt).Seconds(), Overrun: now.After(h.ExpiresAt)})
}

func (m *Manager) snapshot(h *held) Lease {
	l := h.Lease
	l.RemainingSeconds = int64(l.ExpiresAt.Sub(m.now()).Round(time.Second) / time.Second)
	return l
}

func (m *Manager) publish(e Event) {
	e.Time = m.now()
	l := e.Lease
	log.Printf("%s resource=%s use=%q lease=%s owner=%q pid=%d", e.Type, l.Resource, l.Use, l.ID, l.Owner, l.PID)
	if m.Observe != nil {
		m.Observe(e)
	}
	for ch := range m.subs {
		select {
		case ch <- e:
		default:
		}
	}
}

// pending describes a request that holds nothing.
func (w *waiter) pending() Lease {
	return Lease{Resource: w.req.Resource, Use: w.req.Use, Owner: w.req.Owner, PID: w.req.PID}
}

func (m *Manager) abandon(w *waiter) {
	m.publish(Event{Type: "abandoned", Lease: w.pending(), WaitedSeconds: m.now().Sub(w.queuedAt).Seconds()})
}

func (m *Manager) entry(w *waiter) QueueEntry {
	return QueueEntry{Position: w.position, Resource: w.req.Resource, Use: w.req.Use, Owner: w.req.Owner,
		PID: w.req.PID, Priority: w.req.Priority.String(), WaitingSeconds: int64(m.now().Sub(w.queuedAt) / time.Second)}
}

// notify calls w's Notify without holding the lock.
func (m *Manager) notify(w *waiter) {
	if w.req.Notify == nil {
		return
	}
	m.mu.Lock()
	if !slices.Contains(m.queue, w) {
		m.mu.Unlock()
		return
	}
	e := m.entry(w)
	if b := m.busy(w); b.Holders > 0 {
		e.Blocker = &b.Holder
	}
	m.mu.Unlock()
	w.req.Notify(e)
}

// Queue lists waiting requests, first come first.
func (m *Manager) Queue() []QueueEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []QueueEntry{}
	for _, w := range m.queue {
		out = append(out, m.entry(w))
	}
	return out
}

func overlaps(a, b []string) bool {
	for _, x := range a {
		if slices.Contains(b, x) {
			return true
		}
	}
	return false
}

func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // no entropy: tokens cannot be issued safely
	}
	return hex.EncodeToString(b[:])
}
