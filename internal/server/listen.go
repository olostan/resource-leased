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

package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"

	"github.com/olostan/resource-leased/internal/config"
	"github.com/olostan/resource-leased/internal/lease"
	"github.com/olostan/resource-leased/internal/telemetry"
)

// ListenUnix creates the API socket (mode 0600). A lock file guarantees that
// only one daemon serves a path, so a leftover socket can be removed safely.
// The returned function releases the lock.
func ListenUnix(path string) (net.Listener, func(), error) {
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, nil, err
	}
	unlock := func() { lock.Close() }
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		unlock()
		return nil, nil, fmt.Errorf("another daemon is already serving %s", path)
	}
	switch fi, err := os.Lstat(path); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		unlock()
		return nil, nil, err
	case fi.Mode()&fs.ModeSocket == 0:
		unlock()
		return nil, nil, fmt.Errorf("%s exists and is not a socket", path)
	default:
		if err := os.Remove(path); err != nil {
			unlock()
			return nil, nil, err
		}
	}
	old := syscall.Umask(0o177) // no window in which others can connect
	l, err := net.Listen("unix", path)
	syscall.Umask(old)
	if err != nil {
		unlock()
		return nil, nil, err
	}
	return l, unlock, nil
}

// Serve runs the daemon until ctx is cancelled.
func Serve(ctx context.Context, c *config.Config, m *lease.Manager, t *telemetry.Collector) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	ul, unlock, err := ListenUnix(c.Socket)
	if err != nil {
		return err
	}
	defer unlock()
	defer ul.Close()

	api := Handler(m, t)
	listeners := []net.Listener{ul}
	handlers := []http.Handler{api}
	if c.HTTP != "" {
		tl, err := net.Listen("tcp4", c.HTTP)
		if err != nil {
			return fmt.Errorf("http %s: %w", c.HTTP, err)
		}
		listeners = append(listeners, tl)
		handlers = append(handlers, LocalOnly(api))
	}

	go m.Run(ctx, c.SweepInterval)

	errc := make(chan error, len(listeners))
	var servers []*http.Server
	for i, l := range listeners {
		s := &http.Server{
			Handler:           handlers[i],
			ReadHeaderTimeout: 10 * time.Second,
			// Cancelling ctx ends waiting, held and event-stream requests.
			BaseContext: func(net.Listener) context.Context { return ctx },
		}
		servers = append(servers, s)
		log.Printf("listening on %s", l.Addr())
		go func(l net.Listener) { errc <- s.Serve(l) }(l)
	}

	var result error
	select {
	case <-ctx.Done():
	case err := <-errc:
		result = err
	}
	cancel()
	shutdown, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	for _, s := range servers {
		if err := s.Shutdown(shutdown); err != nil {
			s.Close()
		}
	}
	return result
}
