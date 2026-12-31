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
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/olostan/resource-leased/internal/config"
)

// ListenUnix creates the API socket. A lock ensures that only one daemon
// serves a path, so a leftover socket can be removed safely. The optional
// permissions widen access beyond the daemon's own user (not on Windows, where
// directory permissions apply). The returned function releases the lock.
func ListenUnix(path string, perms ...Permissions) (net.Listener, func(), error) {
	p := Permissions{Mode: 0o600}
	if len(perms) > 0 {
		p = perms[0]
	}
	unlock, err := lockSocket(path + ".lock")
	if err != nil {
		return nil, nil, err
	}
	if err := removeStale(path); err != nil {
		unlock()
		return nil, nil, err
	}
	l, err := listenPrivate(path, p)
	if err != nil {
		unlock()
		return nil, nil, err
	}
	return l, unlock, nil
}

// Permissions of the API socket.
type Permissions struct {
	Mode  fs.FileMode // e.g. 0o660
	Group string      // group to own the socket; "" leaves the default
}

// Serve runs the daemon until ctx is cancelled.
func Serve(ctx context.Context, c *config.Config, r *Reloader) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	ul, unlock, err := ListenUnix(c.Socket, Permissions{Mode: c.SocketMode, Group: c.SocketGroup})
	if err != nil {
		return err
	}
	defer unlock()
	defer ul.Close()
	// Lets the Windows installer stop the daemon it replaces.
	pidFile := c.Socket + ".pid"
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		log.Printf("pid file: %v", err)
	} else {
		defer os.Remove(pidFile)
	}

	m := r.Manager
	api := Handler(m, r.Collector)
	listeners := []net.Listener{ul}
	handlers := []http.Handler{withReload(api, r)}
	if c.HTTP != "" {
		tl, err := net.Listen("tcp4", c.HTTP)
		if err != nil {
			return fmt.Errorf("http %s: %w", c.HTTP, err)
		}
		listeners = append(listeners, tl)
		handlers = append(handlers, LocalOnly(api))
	}

	go m.Run(ctx)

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
