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

// Package client talks to the daemon over its Unix socket.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"syscall"

	"github.com/olostan/resource-leased/internal/server"
)

// Client is a daemon API client.
type Client struct {
	HTTP *http.Client
	Base string
}

// New returns a client for the socket at path. It refuses a socket owned by
// another user, which matters for the world-writable /tmp fallback.
func New(path string) *Client {
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		fi, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
			return nil, fmt.Errorf("%s is owned by uid %d, not by you", path, st.Uid)
		}
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}
	return &Client{HTTP: &http.Client{Transport: &http.Transport{DialContext: dial}}, Base: "http://localhost"}
}

// Status fetches the state of all resources.
func (c *Client) Status(ctx context.Context) (server.StatusResponse, error) {
	var out server.StatusResponse
	code, err := c.do(ctx, http.MethodGet, "/v1/status", nil, &out)
	if err == nil && code != http.StatusOK {
		err = fmt.Errorf("status: HTTP %d", code)
	}
	return out, err
}

// Post calls a POST endpoint. API-level failures are reported in the response.
// An acquire with a wait blocks until the daemon answers or ctx is cancelled.
func (c *Client) Post(ctx context.Context, path string, body any) (server.Response, error) {
	var out server.Response
	_, err := c.do(ctx, http.MethodPost, path, body, &out)
	return out, err
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) (int, error) {
	var r io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		r = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, r)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, fmt.Errorf("cannot reach daemon (is `resource-leased daemon` running?): %w", err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return resp.StatusCode, fmt.Errorf("bad response (HTTP %d): %w", resp.StatusCode, err)
	}
	return resp.StatusCode, nil
}
