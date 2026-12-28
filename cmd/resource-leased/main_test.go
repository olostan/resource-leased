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

package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/olostan/resource-leased/internal/config"
	"github.com/olostan/resource-leased/internal/lease"
	"github.com/olostan/resource-leased/internal/server"
)

type alive struct{}

func (alive) StartTime(int) (uint64, error) { return 1, nil }

func TestETA(t *testing.T) {
	for in, want := range map[int64]string{860: "est. release in: ~14m 20s", -190: "overdue by 3m 10s", 7260: "est. release in: ~2h 1m"} {
		if got := eta(in); got != want {
			t.Errorf("%d: %q", in, got)
		}
	}
}

func TestCLI(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "s.sock")
	l, unlock, err := server.ListenUnix(socket)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	cfg, _ := config.Parse([]byte(config.Default))
	m := lease.NewManager(cfg, alive{})
	s := &http.Server{Handler: server.Handler(m)}
	go s.Serve(l)
	defer s.Close()

	rlease := func(ppid int, args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		args = append(args, "--socket", socket, "--config", filepath.Join(dir, "none.yaml"))
		code := app{stdout: &out, stderr: &errb, ppid: ppid}.run(args)
		return code, strings.TrimSpace(out.String()), errb.String()
	}

	code, token, _ := rlease(50, "acquire", "gpu0", "--ttl", "30m")
	if code != 0 || len(token) != 16 || m.Status()[0].Lease.PID != 50 {
		t.Fatalf("%d %q", code, token)
	}
	code, _, stderr := rlease(60, "acquire", "--wait", "0", "gpu0")
	if code != exitBusy || !strings.Contains(stderr, token) || !strings.Contains(stderr, "--wait 5m") {
		t.Fatalf("%d %s", code, stderr)
	}
	code, out, _ := rlease(60, "acquire", "gpu0", "--wait", "10ms", "--json")
	var resp server.Response
	if json.Unmarshal([]byte(out), &resp) != nil || code != exitBusy || resp.Error != "busy" {
		t.Fatalf("%d %s", code, out)
	}
	// `--token "$unset"` must not fall back to the caller's own pid.
	if code, _, _ := rlease(50, "release", "gpu0", "--token", ""); code != exitError || !m.Status()[0].Busy {
		t.Fatal("empty token released a lease")
	}
	if _, out, _ := rlease(60, "release", "gpu0"); !strings.HasPrefix(out, "nothing to release") {
		t.Fatal(out)
	}
	if code, _, _ := rlease(60, "renew", "gpu0"); code != exitError {
		t.Fatal("renew by non-holder")
	}
	if _, out, _ := rlease(60, "status"); !strings.Contains(out, "est. release in") {
		t.Fatal(out)
	}
	if code, out, _ := rlease(60, "release", "gpu0", "--token", token); code != 0 || out != "released gpu0" {
		t.Fatal(code, out)
	}
	if st := m.Status(); st[0].Busy {
		t.Fatal("still busy")
	}
	if _, _, stderr := rlease(60, "acquire", "gpu9"); !strings.Contains(stderr, "available: gpu0, gpu1") {
		t.Fatal(stderr)
	}
	if code, _, _ := rlease(1, "acquire", "gpu0"); code != exitError {
		t.Fatal("must not bind to init")
	}
}

func TestHelpCoversEverything(t *testing.T) {
	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := app{stdout: &out, stderr: &errb, ppid: 50}.run(args)
		return code, out.String(), errb.String()
	}
	for cmd, text := range commandHelp {
		if !strings.Contains(usage, "\n  "+cmd) {
			t.Errorf("%s is missing from the overview", cmd)
		}
		var o options
		flags(cmd, &o).VisitAll(func(f *flag.Flag) {
			common := f.Name == "config" || f.Name == "socket"
			if !common && !strings.Contains(text, "--"+f.Name) {
				t.Errorf("%s: --%s is undocumented", cmd, f.Name)
			}
		})
		// Help needs no daemon or config, and goes to stdout.
		for _, args := range [][]string{{cmd, "--help"}, {cmd, "-h"}, {"help", cmd}} {
			if code, out, errText := run(args...); code != 0 || out != text || errText != "" {
				t.Errorf("%v: %d %q %q", args, code, out, errText)
			}
		}
	}
	code, _, errText := run("acquire", "gpu0", "--tll", "5m")
	if code != exitError || !strings.Contains(errText, "rlease acquire --help") {
		t.Errorf("%d %q", code, errText)
	}
}
