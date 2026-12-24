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

// Package config loads the daemon configuration and resolves default paths.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"
)

// DefaultHTTPAddr is the default localhost API address.
const DefaultHTTPAddr = "127.0.0.1:17420"

// Default is written by `install` and used when no config file exists.
const Default = `# resource-leased configuration

# Localhost HTTP API. Only 127.0.0.1 is accepted; set to "" to disable.
http: "127.0.0.1:17420"

# Unix socket. Default: $XDG_RUNTIME_DIR/resource-leased.sock,
# or /tmp/resource-leased-$UID.sock.
# socket: ""

# How often lease owners are checked for liveness.
sweep_interval: 2s

# Advisory TTL used when a caller gives none.
default_ttl: 30m

# Usage history for "rlease stats". It stays on this machine.
# Default: $XDG_STATE_HOME/resource-leased/history.jsonl; set to "" to disable.
# history_file: ""

resources:
  gpu0:
    description: "RTX 3080 Ti"
    aliases: [3080ti]
    env:
      CUDA_VISIBLE_DEVICES: "0"
  gpu1:
    description: "RTX 3060"
    aliases: ["3060"]
    env:
      CUDA_VISIBLE_DEVICES: "1"

  # A model server that spans both GPUs. Uncomment to use:
  #   rlease acquire llm --use qwen4 --ttl 5m
  # llm:
  #   description: "llama.cpp router"
  #   endpoint: "http://127.0.0.1:8080"   # lets tools find this resource
  #   labels: {kind: llm}
  #   requires: [gpu0, gpu1]   # taken together, all or nothing
  #   shared_by: use           # holders with the same --use run side by side
  #   # Run before gpu0/gpu1 goes to anyone else (copy configs/llama-unload.py).
  #   unload: ["/usr/bin/python3", "-I", "/path/to/llama-unload.py", "http://127.0.0.1:8080"]
`

// Resource describes one leasable resource.
type Resource struct {
	Description string            `yaml:"description"`
	Aliases     []string          `yaml:"aliases"`
	Env         map[string]string `yaml:"env"`

	// Endpoint is the URL of the service behind the resource, and Labels are
	// free-form. Both only help clients find the right resource.
	Endpoint string            `yaml:"endpoint"`
	Labels   map[string]string `yaml:"labels"`

	// Requires makes this a composite: leasing it takes all of these plain
	// resources, atomically.
	Requires []string `yaml:"requires"`
	// SharedBy "use" lets requests with the same non-empty use hold it at once.
	SharedBy string `yaml:"shared_by"`
	// Unload is a command (argv, no shell) run before a required resource is
	// handed to someone who is not leasing this composite.
	Unload []string `yaml:"unload"`
}

// Config is the parsed configuration.
type Config struct {
	Socket        string
	HTTP          string // empty disables the TCP listener
	SweepInterval time.Duration
	DefaultTTL    time.Duration
	History       string // usage history file; empty disables
	Resources     map[string]Resource
}

type file struct {
	Socket        string              `yaml:"socket"`
	HTTP          *string             `yaml:"http"`
	SweepInterval string              `yaml:"sweep_interval"`
	DefaultTTL    string              `yaml:"default_ttl"`
	History       *string             `yaml:"history_file"`
	Resources     map[string]Resource `yaml:"resources"`
}

// Path returns the default config file path.
func Path() string {
	if p := os.Getenv("RLEASE_CONFIG"); p != "" {
		return p
	}
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "resource-leased", "config.yaml")
}

// DefaultSocket returns the default Unix socket path.
func DefaultSocket() string {
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(dir, "resource-leased.sock")
	}
	return "/tmp/resource-leased-" + strconv.Itoa(os.Getuid()) + ".sock"
}

// DefaultHistory returns the default usage history path.
func DefaultHistory() string {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "resource-leased", "history.jsonl")
}

// Load reads path. A missing file yields the built-in defaults.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Parse([]byte(Default))
	}
	if err != nil {
		return nil, err
	}
	c, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Parse parses and validates YAML (or JSON) configuration.
func Parse(data []byte) (*Config, error) {
	var f file
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	c := &Config{Socket: f.Socket, HTTP: DefaultHTTPAddr, Resources: f.Resources}
	if c.Socket == "" {
		c.Socket = DefaultSocket()
	}
	c.History = DefaultHistory()
	if f.History != nil {
		c.History = *f.History
	}
	if c.History != "" && !filepath.IsAbs(c.History) {
		return nil, fmt.Errorf("history_file must be an absolute path or empty, got %q", c.History)
	}
	if f.HTTP != nil {
		c.HTTP = *f.HTTP
	}
	if c.HTTP != "" {
		host, _, err := net.SplitHostPort(c.HTTP)
		if err != nil || host != "127.0.0.1" {
			return nil, fmt.Errorf("http must be 127.0.0.1:<port> or empty, got %q", c.HTTP)
		}
	}
	var err error
	if c.SweepInterval, err = duration("sweep_interval", f.SweepInterval, 2*time.Second); err != nil {
		return nil, err
	}
	if c.DefaultTTL, err = duration("default_ttl", f.DefaultTTL, 30*time.Minute); err != nil {
		return nil, err
	}
	if len(c.Resources) == 0 {
		return nil, errors.New("no resources configured")
	}
	names := make([]string, 0, len(c.Resources))
	for n := range c.Resources {
		names = append(names, n)
	}
	sort.Strings(names)
	seen := map[string]bool{}
	for _, n := range names {
		for _, id := range append([]string{n}, c.Resources[n].Aliases...) {
			if id == "" || seen[id] {
				return nil, fmt.Errorf("empty or duplicate resource name/alias %q", id)
			}
			seen[id] = true
		}
	}
	canonical := map[string]string{}
	for _, n := range names {
		canonical[n] = n
		for _, a := range c.Resources[n].Aliases {
			canonical[a] = n
		}
	}
	for _, n := range names {
		r := c.Resources[n]
		if r.SharedBy != "" && r.SharedBy != "use" {
			return nil, fmt.Errorf(`%s: shared_by must be "use"`, n)
		}
		if len(r.Unload) > 0 && len(r.Requires) == 0 {
			return nil, fmt.Errorf("%s: unload needs requires", n)
		}
		if r.Endpoint != "" {
			u, err := url.Parse(r.Endpoint)
			if err != nil || u.Scheme == "" || u.Host == "" {
				return nil, fmt.Errorf("%s: endpoint must be a URL such as http://127.0.0.1:8080", n)
			}
			if u.User != nil { // status is readable by any local process
				return nil, fmt.Errorf("%s: endpoint must not contain credentials", n)
			}
		}
		members := map[string]bool{}
		for i, m := range r.Requires {
			target, ok := canonical[m]
			switch {
			case !ok:
				return nil, fmt.Errorf("%s: requires unknown resource %q", n, m)
			case len(c.Resources[target].Requires) > 0 || target == n:
				return nil, fmt.Errorf("%s: may only require plain resources, not %q", n, m)
			case members[target]:
				return nil, fmt.Errorf("%s: requires %q twice", n, m)
			}
			members[target] = true
			r.Requires[i] = target
		}
	}
	return c, nil
}

func duration(name, s string, def time.Duration) (time.Duration, error) {
	if s == "" {
		return def, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s: invalid duration %q", name, s)
	}
	return d, nil
}
