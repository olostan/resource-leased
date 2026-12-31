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
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"

	"github.com/olostan/resource-leased/internal/config"
	"github.com/olostan/resource-leased/internal/lease"
	"github.com/olostan/resource-leased/internal/telemetry"
)

// ReloadResponse is the reply of POST /v1/reload.
type ReloadResponse struct {
	Reloaded      bool     `json:"reloaded"`
	RestartNeeded []string `json:"restart_needed,omitempty"` // changed settings that were not applied
	Error         string   `json:"error,omitempty"`
	Message       string   `json:"message,omitempty"`
}

// Reloader re-reads the configuration file of a running daemon.
type Reloader struct {
	Path      string
	Started   config.Config // as read at startup
	Manager   *lease.Manager
	Collector *telemetry.Collector

	mu sync.Mutex
}

// Reload applies the file. On any error the running configuration is kept. A
// missing file is an error rather than a reason to fall back to the defaults.
func (r *Reloader) Reload() (ReloadResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	data, err := os.ReadFile(r.Path)
	if err != nil {
		return ReloadResponse{}, err
	}
	c, err := config.Parse(data)
	if err != nil {
		return ReloadResponse{}, fmt.Errorf("%s: %w", r.Path, err)
	}
	if err := r.Manager.Reload(c); err != nil {
		return ReloadResponse{}, err
	}
	r.Collector.SetPath(c.History)
	r.Collector.SetMaxMB(c.HistoryMaxMB)
	resp := ReloadResponse{Reloaded: true}
	if c.HTTP != r.Started.HTTP {
		resp.RestartNeeded = append(resp.RestartNeeded, "http")
	}
	if c.Socket != r.Started.Socket {
		resp.RestartNeeded = append(resp.RestartNeeded, "socket")
	}
	if c.SocketMode != r.Started.SocketMode || c.SocketGroup != r.Started.SocketGroup {
		resp.RestartNeeded = append(resp.RestartNeeded, "socket permissions")
	}
	if c.LogFile != r.Started.LogFile {
		resp.RestartNeeded = append(resp.RestartNeeded, "log_file")
	}
	log.Printf("reloaded %s", r.Path)
	return resp, nil
}

// withReload adds POST /v1/reload to next. It is served on the Unix socket
// only, so that only the daemon's own user can trigger it.
func withReload(next http.Handler, r *Reloader) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", next)
	mux.HandleFunc("/v1/reload", method(http.MethodPost, func(w http.ResponseWriter, _ *http.Request) {
		resp, err := r.Reload()
		if err != nil {
			write(w, http.StatusBadRequest, ReloadResponse{Error: "invalid", Message: err.Error()})
			return
		}
		write(w, http.StatusOK, resp)
	}))
	return mux
}
