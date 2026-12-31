# HTTP API

The same JSON API is served on:

- a Unix socket, mode 0600 unless configured otherwise. A user's daemon has
  `$XDG_RUNTIME_DIR/resource-leased.sock` (fallback
  `/tmp/resource-leased-$UID.sock`); other locations are in
  [CONFIGURATION.md](CONFIGURATION.md);
- `http://127.0.0.1:17420` (`http:` in the config). Any local user can reach
  it; set `http: ""` to disable. Requests with an `Origin` header or a
  non-local `Host` get 403, so web pages cannot drive it.

```sh
S=$XDG_RUNTIME_DIR/resource-leased.sock
```

Durations are Go durations: `90s`, `30m`, `2h`, `1h30m` (no `d`).

## GET /v1/status

```sh
curl -s --unix-socket $S http://localhost/v1/status
```

```json
{"resources":[{"name":"gpu0","description":"RTX 3080 Ti","aliases":["3080ti"],
 "env":{"CUDA_VISIBLE_DEVICES":"0"},"busy":true,"waiters":0,
 "lease":{"lease_id":"9f2c4a1b7e0d3c55","resource":"gpu0","owner":"train",
  "pid":4242,"bound":"pid","started_at":"2026-01-01T12:00:00Z",
  "expires_at":"2026-01-01T12:30:00Z","remaining_seconds":1790}}]}
```

`remaining_seconds` is negative when overdue; the lease is still held.

`version` is the daemon's build version (absent before this field existed).
A resource may carry `endpoint` and `labels` from the config, to match it to a
service.

`queue` lists waiting requests, next first:
`{"position":1,"resource":"gpu0","owner":"b","pid":4300,"priority":"normal",
"waiting_seconds":42}`.
`position` counts only requests for the same hardware.

`leases` lists every lease using that hardware, so a lease on `llm` also appears
under `gpu0`; `lease` is the one expected to last longest. Each lease names the
`resource` it was taken on and its `use`. `requires` and `shared` describe the
configuration.

## POST /v1/acquire

| Field | Meaning |
|---|---|
| `resource` | name or alias (required) |
| `use` | what it is for, e.g. a model name: up to 128 of `A-Za-z0-9._:/+-`. Equal values share a `shared_by: use` resource |
| `pid` | owner process; required unless `hold_connection` |
| `ttl` | advisory ETA, counted from the grant; default `default_ttl` |
| `wait` | queue (FIFO) for up to this long; default no wait |
| `owner` | label shown to others |
| `priority` | `low`, `normal` (default) or `high`: order in the queue, never preempts |
| `hold_connection` | tie the lease to this request's connection |
| `progress` | stream your queue position while waiting |

```sh
curl -s --unix-socket $S http://localhost/v1/acquire \
  -d "{\"resource\":\"gpu0\",\"pid\":$$,\"ttl\":\"30m\",\"wait\":\"5m\",\"owner\":\"me\"}"
```

`200`: `{"acquired":true,"lease":{...},"env":{...}}`
`409`: `{"error":"busy","message":"...","lease":{...},"holders":2,"waiters":1}`,
where `lease` is the blocking lease expected to last longest (it may be on
another resource that shares hardware), `holders` counts the blocking leases
and `waiters` the queued requests for the same hardware.
`502`: `{"error":"unload_failed"}`: an `unload` command failed; nothing is held.

Closing the connection while waiting withdraws the request.

### Queue progress

With `"progress": true`, a request that has to wait gets `application/x-ndjson`:
one line when queued and one whenever its position changes, then the outcome.

```
{"queued":true,"position":2,"lease":{the lease you are waiting for}}
{"queued":true,"position":1,"lease":{...}}
{"acquired":true,"lease":{yours},"env":{...}}
```

The status is `200` once the first line is sent, so a later failure arrives as
the last line, with `error` set. Check the body, not only the status. A request
that does not wait gets the ordinary reply and status codes.

### Stream-bound leases

With `"hold_connection": true` the response is `application/x-ndjson`: the
acquire reply is the first line, and the lease lasts while the connection stays
open. If the lease ends some other way (release call, or a supplied `pid`
exits), a second line `{"released":true}` is sent and the stream ends.

```sh
curl -sN --unix-socket $S http://localhost/v1/acquire \
  -d '{"resource":"gpu0","hold_connection":true,"owner":"curl"}'   # Ctrl-C releases
```

## POST /v1/release

`{"resource", "token"}` or `{"resource", "pid"}`. A token, if given, wins.

```sh
curl -s --unix-socket $S http://localhost/v1/release -d "{\"resource\":\"gpu0\",\"pid\":$$}"
```

Always `200` for a known resource: `{"released":true}`, or `{"released":false}`
if the caller holds nothing there. Release on the resource you acquired (`llm`,
not `gpu0`). By `pid`, all of that process's leases on it are released; renew
by `pid` likewise renews all of them.

## POST /v1/renew

`{"resource", "ttl", "token"|"pid"}` sets `expires_at = now + ttl`. `200` with
`lease`, or `409 {"error":"not_holder"}`.

```sh
curl -s --unix-socket $S http://localhost/v1/renew -d "{\"resource\":\"gpu0\",\"pid\":$$,\"ttl\":\"20m\"}"
```

## POST /v1/reload

Unix socket only. Re-reads the config file and keeps leases and the queue.

```sh
curl -s --unix-socket $S -X POST http://localhost/v1/reload
```

`200`: `{"reloaded":true,"restart_needed":["http"]}`. `400` with `message`:
nothing changed (bad or missing file, or a held resource would be removed or
have its `requires` changed).

## GET /v1/events

Server-sent events. Each `data:` is `{"type","time","lease"}`, plus
`waited_seconds`, `held_seconds` and `overrun` where they apply.

| `type` | Meaning |
|---|---|
| `queued` | a request started waiting |
| `acquire` | granted (with `waited_seconds`) |
| `renew`, `release` | changed or ended by its owner |
| `reclaim` | ended because the owner process died |
| `rejected` | busy, and the caller did not wait |
| `abandoned` | left the queue: timeout, disconnect or process exit |
| `unload_failed` | an `unload` command failed |

A subscriber that falls behind loses events; use status for the truth.

```sh
curl -sN --unix-socket $S http://localhost/v1/events
```

## GET /v1/stats

`?since=24h` (default). `{"enabled":true,"since":"...","rows":[{"resource","use",
"owner","leases","held_seconds","wait_seconds","max_wait_seconds","overruns",
"reclaimed","rejected","abandoned"}]}`

```sh
curl -s --unix-socket $S 'http://localhost/v1/stats?since=168h'
```

## GET /metrics

Prometheus text: `rlease_busy`, `rlease_leases_active`, `rlease_queue_length`,
`rlease_held_seconds_total`, `rlease_wait_seconds_total` (all per `resource`)
and `rlease_events_total{resource,event}`.

```yaml
scrape_configs:
  - job_name: rlease
    static_configs: [{targets: ["127.0.0.1:17420"]}]
```

## Errors

| HTTP | `error` |
|---|---|
| 400 | `invalid` (bad JSON or duration, missing or dead pid) |
| 403 | `forbidden` (TCP listener only) |
| 404 | `unknown_resource` |
| 405 | `invalid` |
| 409 | `busy`, `not_holder` |
| 502 | `unload_failed` |
| 503 | `shutting_down` |
