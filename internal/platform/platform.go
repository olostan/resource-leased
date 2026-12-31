// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

// Package platform holds what differs between operating systems: where files
// live, and which daemon sockets a client may trust.
package platform

import (
	"context"
	"net"
	"os"
	"time"
)

// Discover returns the socket a client should use when none was given: the
// user's own daemon, else the system-wide one. The daemon itself must not use
// this.
func Discover() string {
	return discover(append(userSockets(), SystemSocket()))
}

// discover prefers a socket that answers over one left behind by a daemon that
// died. With none, it names an existing or else the first path, for the error.
func discover(candidates []string) string {
	for _, p := range candidates {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		conn, err := Dial(ctx, p)
		cancel()
		if err == nil {
			conn.Close()
			return p
		}
	}
	for _, p := range candidates {
		if _, err := os.Lstat(p); err == nil {
			return p
		}
	}
	return candidates[0]
}

// Dial connects to a daemon socket, refusing one that another user could have
// planted.
func Dial(ctx context.Context, path string) (net.Conn, error) {
	if err := checkSocket(path); err != nil {
		return nil, err
	}
	var d net.Dialer
	return d.DialContext(ctx, "unix", path)
}
