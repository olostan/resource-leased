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

package proc

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestStartTime(t *testing.T) {
	root := t.TempDir()
	write := func(pid, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, pid), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, pid, "stat"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const tail = " 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 4242 0 0\n"
	write("10", "10 (a ) b (c) S"+tail)
	write("11", "11 (zombie) Z"+tail)
	write("12", "garbage")
	r := Reader{Root: root}

	if got, err := r.StartTime(10); err != nil || got != 4242 {
		t.Fatalf("live: %d, %v", got, err)
	}
	for _, pid := range []int{0, -1, 11, 99} {
		if _, err := r.StartTime(pid); !errors.Is(err, ErrDead) {
			t.Errorf("pid %d: want ErrDead, got %v", pid, err)
		}
	}
	if _, err := r.StartTime(12); err == nil || errors.Is(err, ErrDead) {
		t.Errorf("malformed stat must not report death: %v", err)
	}
}
