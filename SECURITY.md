# Security policy

Please do not report vulnerabilities in public issues. Use **Report a
vulnerability** on the repository's Security tab (GitHub private reporting).
Only the latest `main` is supported.

## Scope

Leases are cooperative, not an access control: any local process that can reach
the API can see lease tokens and release leases. That is by design. In scope are
things such as access by other users to the Unix socket, a web page reaching the
localhost API, a caller influencing what an `unload` command executes, or
`install` writing outside its intended paths.
