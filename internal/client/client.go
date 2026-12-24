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
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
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
	return c.PostProgress(ctx, path, body, nil)
}

// PostProgress is Post, passing each "queued" progress line to queued.
func (c *Client) PostProgress(ctx context.Context, path string, body any, queued func(server.Response)) (server.Response, error) {
	resp, err := c.send(ctx, http.MethodPost, path, body)
	if err != nil {
		return server.Response{}, err
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(resp.Body)
	for {
		var out server.Response
		if err := dec.Decode(&out); err != nil {
			return out, fmt.Errorf("bad response (HTTP %d): %w", resp.StatusCode, err)
		}
		if !out.Queued {
			return out, nil
		}
		if queued != nil {
			queued(out)
		}
	}
}

// Reload asks the daemon to re-read its configuration file.
func (c *Client) Reload(ctx context.Context) (server.ReloadResponse, error) {
	var out server.ReloadResponse
	code, err := c.do(ctx, http.MethodPost, "/v1/reload", nil, &out)
	if code == http.StatusNotFound {
		return out, errors.New("the running daemon cannot reload: upgrade and restart it")
	}
	return out, err
}

// Get decodes the JSON reply of a GET endpoint into out.
func (c *Client) Get(ctx context.Context, path string, out any) error {
	code, err := c.do(ctx, http.MethodGet, path, nil, out)
	if err == nil && code != http.StatusOK {
		err = fmt.Errorf("%s: HTTP %d", path, code)
	}
	return err
}

// Events calls handle with the JSON of each event until ctx is cancelled or
// the daemon goes away.
func (c *Client) Events(ctx context.Context, handle func(string)) error {
	resp, err := c.send(ctx, http.MethodGet, "/v1/events", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	lines := bufio.NewScanner(resp.Body)
	for lines.Scan() {
		if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
			handle(data)
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	if err := lines.Err(); err != nil {
		return err
	}
	return errors.New("event stream ended: the daemon stopped")
}

func (c *Client) send(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach daemon (is `resource-leased daemon` running?): %w", err)
	}
	return resp, nil
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) (int, error) {
	resp, err := c.send(ctx, method, path, body)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return resp.StatusCode, fmt.Errorf("bad response (HTTP %d): %w", resp.StatusCode, err)
	}
	return resp.StatusCode, nil
}
