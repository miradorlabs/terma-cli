# Contributing

Thanks for helping improve `terma`. Bug reports, fixes and new agent integrations are all welcome.

For a security issue, follow [SECURITY.md](SECURITY.md) instead of opening an issue.

## Before you start

Open an issue before a large change or a new agent integration, so we can agree on the approach before you write it.

## Build and test

You need Go at the version in `go.mod`. With an older Go, `GOTOOLCHAIN=auto` (the default) downloads it.

```bash
make check     # format check, vet, lint, semconv check, tests
make format    # go fix + gofmt
make install   # build and install terma from this checkout
```

Run tests and manual commands with `TERMA_ENV=dev`. The `Makefile` sets it for you. Without it, `terma setup` signs in against production.

`AGENTS.md` lists the commands, contracts and invariants in more detail. It is written for coding agents, but it is the best short guide for people too.

## House rules

`go test ./internal/boundary/...` enforces most of these, so CI will tell you if you break one:

- **No comments in Go code**, except `//go:` and `//nolint:` directives. Name things so the code explains itself, and put the reasoning in the pull request description, where reviewers read it. Comments are fine in YAML, shell scripts and the `Makefile`.
- **Agents stay isolated.** Each coding agent lives in `internal/agents/<name>` and is wired in only by `internal/agents/builtin`.
- **Hooks stay offline and fast.** `internal/hooks` never imports the network or the keychain, and `prepare-commit-msg` stays under 50 ms (`make bench-hook`).
- **Wire names are frozen.** Commit trailers, hook events and emitted attributes come from `semconv/registry`. Change them there and run `make semconv`.
- **Never write into a user's repository.** Git hooks go in `.git/hooks` only.

## Pull requests

- Keep each pull request to one change, with tests.
- Explain what changed and why in the description.
- A maintainer other than the author must approve before merge, and CI must be green.

By contributing, you agree that your contribution is licensed under the [MIT License](LICENSE).
