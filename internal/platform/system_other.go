// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

//go:build !windows && !darwin

package platform

// Locations of a system-wide daemon.
func SystemConfig() string  { return "/etc/resource-leased/config.yaml" }
func SystemSocket() string  { return "/run/resource-leased/rlease.sock" }
func SystemHistory() string { return "/var/lib/resource-leased/history.jsonl" }
