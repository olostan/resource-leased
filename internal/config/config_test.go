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
	"testing"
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
		"non-loopback":  "http: 0.0.0.0:1\nresources: {a: {}}",
		"unknown key":   "htp: x\nresources: {a: {}}",
		"no resources":  "http: ''",
		"alias clash":   "resources: {a: {}, b: {aliases: [a]}}",
		"bad duration":  "default_ttl: soon\nresources: {a: {}}",
		"zero interval": "sweep_interval: 0s\nresources: {a: {}}",
	} {
		if _, err := Parse([]byte(in)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}
