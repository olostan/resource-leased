# Contributing

Bug reports and pull requests are welcome. For anything larger than a small fix,
please open an issue first so we can agree on the approach.

## Development

Requires Go 1.22 or later and Python 3.10 or later. CI builds and tests on
Linux, macOS and Windows; `GOOS=windows go vet ./...` and `GOOS=darwin go vet
./...` catch most portability mistakes locally. `ci/smoke-*` install the service
for real and are for CI runners only.

Clients live in `rlease/` (Go) and `clients/python/`. A protocol change updates
them in the same pull request. Releasing is described in
[docs/PUBLISHING.md](docs/PUBLISHING.md).

```sh
make test    # go vet, go test -race and the Python tests
make build   # static binary in bin/
```

To try a change without touching an installed daemon, give it its own socket
and turn the TCP listener off:

```sh
printf 'http: ""\nsocket: /tmp/rl-dev.sock\nresources: {gpu0: {}}\n' > /tmp/rl-dev.yaml
bin/resource-leased daemon --config /tmp/rl-dev.yaml
bin/resource-leased status --config /tmp/rl-dev.yaml
```

## Guidelines

- Run `gofmt` and `make test` before opening a pull request. `main` accepts a
  change only through CI: the `test` check must pass.
- **Tests must be hermetic:** run no external programs and connect only to
  servers the test starts itself. Inject side effects (see `lease.Prober` and
  `install.Installer`). Never touch the real systemd session or home directory.
- Keep the daemon small and dependencies few.
- Update `docs/API.md` and `AGENTS.md` when behaviour changes.
- New source files start with the same license header as the existing ones.

## License

Unless you state otherwise, contributions you submit are licensed under the
[Apache License 2.0](LICENSE), as described in section 5 of that license. No
separate contributor agreement is required.
