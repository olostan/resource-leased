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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/olostan/resource-leased/internal/config"
	"github.com/olostan/resource-leased/internal/lease"
	"github.com/olostan/resource-leased/internal/telemetry"
)

type alwaysAlive struct{}

func (alwaysAlive) StartTime(int) (uint64, error) { return 1, nil }

func TestReloadEndpoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("history_file: ''\n"+s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("resources: {a: {}}")
	c, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	r := &Reloader{Path: path, Started: *c, Manager: lease.NewManager(c, alwaysAlive{}), Collector: telemetry.New("")}
	s := httptest.NewServer(withReload(Handler(r.Manager), r))
	defer s.Close()
	post := func() int {
		t.Helper()
		resp, err := s.Client().Post(s.URL+"/v1/reload", "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	write("resources: {a: {}, b: {}}")
	if post() != http.StatusOK || len(r.Manager.Status()) != 2 {
		t.Fatal("not reloaded")
	}
	write("resources: {")
	if post() != http.StatusBadRequest || len(r.Manager.Status()) != 2 {
		t.Fatal("a broken file must change nothing")
	}
	os.Remove(path)
	if post() != http.StatusBadRequest || len(r.Manager.Status()) != 2 {
		t.Fatal("a missing file must not reset to defaults")
	}
	write("http: ''\nsocket: /tmp/x\nresources: {a: {}}")
	got, err := r.Reload()
	if err != nil || !slices.Equal(got.RestartNeeded, []string{"http", "socket"}) {
		t.Fatalf("%+v %v", got, err)
	}

	// The handler used for TCP has no reload endpoint.
	rec := httptest.NewRecorder()
	Handler(r.Manager).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/reload", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatal(rec.Code)
	}
}
