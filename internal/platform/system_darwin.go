// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

package platform

const systemDir = "/Library/Application Support/resource-leased"

// Locations of a system-wide daemon.
func SystemConfig() string  { return systemDir + "/config.yaml" }
func SystemSocket() string  { return systemDir + "/run/rlease.sock" }
func SystemHistory() string { return systemDir + "/state/history.jsonl" }
