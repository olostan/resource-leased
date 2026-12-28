# Copyright 2026 Valentyn Shybanov
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
#
# SPDX-License-Identifier: Apache-2.0

BIN := bin/resource-leased

.PHONY: build test install uninstall clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(BIN) ./cmd/resource-leased

test:
	go vet ./...
	go test -race -count=1 ./...
	PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s clients/python/tests

install: build
	$(BIN) install

uninstall: build
	$(BIN) uninstall

clean:
	rm -rf bin
