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

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultsAndExample(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "missing.yaml"))
	if err != nil || c.HTTP != DefaultHTTPAddr || len(c.Resources) != 2 {
		t.Fatalf("%+v, %v", c, err)
	}
	example, err := os.ReadFile("../../configs/config.example.yaml")
	if err != nil || string(example) != Default {
		t.Fatalf("configs/config.example.yaml differs from Default: %v", err)
	}
}

func TestParse(t *testing.T) {
	c, err := Parse([]byte(`{"http": "", "resources": {"llama": {}}}`))
	if err != nil || c.HTTP != "" {
		t.Fatalf("empty http must disable: %+v, %v", c, err)
	}
	for name, in := range map[string]string{
		"non-loopback":   "http: 0.0.0.0:1\nresources: {a: {}}",
		"unknown key":    "htp: x\nresources: {a: {}}",
		"no resources":   "http: ''",
		"alias clash":    "resources: {a: {}, b: {aliases: [a]}}",
		"bad duration":   "default_ttl: soon\nresources: {a: {}}",
		"zero interval":  "sweep_interval: 0s\nresources: {a: {}}",
		"unknown member": "resources: {a: {requires: [x]}}",
		"nested":         "resources: {a: {}, b: {requires: [a]}, c: {requires: [b]}}",
		"self":           "resources: {a: {requires: [a]}}",
		"twice":          "resources: {a: {aliases: [z]}, b: {requires: [a, z]}}",
		"bad shared_by":  "resources: {a: {shared_by: owner}}",
		"bare endpoint":  "resources: {a: {endpoint: '127.0.0.1:8080'}}",
		"secret in url":  "resources: {a: {endpoint: 'http://u:p@h'}}",
		"lone unload":    "resources: {a: {unload: [x]}}",
	} {
		if _, err := Parse([]byte(in)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

// The commented llm example must work once uncommented.
func TestCompositeExample(t *testing.T) {
	_, block, ok := strings.Cut(Default, "  # llm:\n")
	if !ok {
		t.Fatal("example missing")
	}
	c, err := Parse([]byte(Default + "  llm:\n" + strings.ReplaceAll(block, "  #   ", "    ")))
	if err != nil || len(c.Resources["llm"].Requires) != 2 || len(c.Resources["llm"].Unload) != 4 {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestServerSettings(t *testing.T) {
	c, err := Parse([]byte(`resources: {gpu0: {}}`))
	if err != nil || c.SocketMode != 0o600 || c.UnloadTimeout != time.Minute || c.HistoryMaxMB != 10 || c.LogFile != "" {
		t.Fatalf("%+v, %v", c, err)
	}
	logFile := filepath.Join(t.TempDir(), "d.log")
	c, err = Parse([]byte("resources: {gpu0: {}}\nsocket_mode: \"0660\"\nsocket_group: gpu\nunload_timeout: 5s\nhistory_max_mb: 1\nlog_file: '" + logFile + "'"))
	if err != nil || c.SocketMode != 0o660 || c.SocketGroup != "gpu" || c.UnloadTimeout != 5*time.Second || c.LogFile != logFile {
		t.Fatalf("%+v, %v", c, err)
	}
	for _, bad := range []string{`socket_mode: "0400"`, `socket_mode: "0700"`, `socket_mode: rw`, "history_max_mb: 0", "log_file: relative", "unload_timeout: -1s"} {
		if _, err := Parse([]byte("resources: {gpu0: {}}\n" + bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
