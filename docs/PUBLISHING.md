# Publishing

A published version cannot be replaced, on PyPI or in the Go module proxy. Fix
mistakes with a new version.

## Python (`rlease` on PyPI)

One-time setup, so that no API token is stored anywhere:

1. Sign in to PyPI and open <https://pypi.org/manage/account/publishing/>.
2. Under "Add a new pending publisher", choose GitHub and enter:

   | Field | Value |
   |---|---|
   | PyPI Project Name | `rlease` |
   | Owner | `olostan` |
   | Repository name | `resource-leased` |
   | Workflow name | `publish-python.yml` |
   | Environment name | `pypi` |

   A pending publisher does not reserve the name; publish soon after.
3. Recommended: in the GitHub repository, Settings, Environments, create `pypi`
   and add yourself as a required reviewer, so each upload waits for you.

Each release:

1. Set `__version__` in `clients/python/src/rlease/__init__.py` and merge it.
2. Tag that commit on `main`:

   ```sh
   git switch main && git pull
   git tag python-v0.2.0 && git push origin python-v0.2.0
   ```

3. Approve the run if you added a reviewer, then check
   <https://pypi.org/project/rlease/>.

## Go (and the daemon)

There is no registry or account: a tag is the release, and it versions the
daemon and the Go client together.

```sh
git switch main && git pull
git tag v0.2.0 && git push origin v0.2.0
GOPROXY=https://proxy.golang.org go list -m github.com/olostan/resource-leased@v0.2.0
```

Pushing the tag runs `release.yml`, which creates the GitHub release and attaches
binaries for Linux, macOS and Windows with their checksums. The last command makes the module proxy fetch it, after which
<https://pkg.go.dev/github.com/olostan/resource-leased/rlease> shows the docs.
Before `v1.0.0` the API may change between minor versions.
