# AGENTS.md

## Commands

Run tests and manual commands with `TERMA_ENV=dev`. The `Makefile` sets it, and without it `terma setup` signs in against production. Any test that can reach login passes `--no-browser`.

```bash
make check        # fmt, vet, lint, semconv, tests, plugin tests
make format       # go fix + gofmt
make semconv      # render internal/semconv from semconv/registry (needs weaver)
make bench-hook   # prepare-commit-msg must stay under 50 ms
TERMA_ENV=dev go test ./internal/hooks/hookrun/ -run TestName
cd test/e2e && make run   # real agent binaries; needs credentials
```

## Contracts and invariants

- **Wire names are frozen across repos.** Never rename commit trailers, hook event names, or emitted events and attributes. Edit `semconv/registry`, run `make semconv` to render `internal/semconv`, and use those constants instead of literals.
- **`internal/routing/testdata/entry_grammar.json` is shared with `mirador-platform`.** Change it here first, because platform CI requires a byte-identical copy. Never ship a policy entry older CLIs reject without bumping the policy major.
- **Never write into a watched repo's working tree or committed files.** Git hooks go in `.git/hooks` only, and terma never removes them once installed, even on teardown or policy-off. Only `install.sh`'s PATH line and `terma launch` functions touch user shell startup files.
- **Hook entries stay dumb one-liners.** Call guarded `terma hook <event>` only so they do nothing once terma is gone. All logic lives in the binary.
- **`prepare-commit-msg` stays local and fast.** Make no network calls and spawn at most one git subprocess, staying under 50 ms.
- **Fail closed and isolate accounts.** Never send data under another account's token or without a bound lane, never read or send a previous terma's state: until the state dir's `format` file reads `1` the machine is not set up and nothing runs, and only `terma setup` (once the account passes its gate) or `terma teardown` removes that state. Fail closed when routing state or sign-in is missing or unreadable.

## Enforcement

| Rule | Enforced by |
|---|---|
| Layering, agent isolation, no Go comments, size & doc limits | `internal/boundary` (`boundary`, `comments`, `size`, `docs`) |
| Offline/keychain-free hooks; entry-point dir resolution | `internal/boundary/network_test.go`, `dirs_test.go` |
| No direct `Spool.Append` in `internal/agents/` (use `hookrun`) | `internal/boundary/spool_test.go` |
| Cross-platform tests setting `HOME` also set `USERPROFILE` | `internal/boundary/home_test.go` |
| Every agent has `Present()`; supported agents discover tools | `agents.Agent`, `internal/agents/builtin/registry_test.go` |
| Hidden commands and `dev`/`local` env stay out of `--help` | `internal/cli/command_surface_test.go` |
| Semconv registry sync; `prepare-commit-msg` < 50 ms | `make semconv-check`, `make bench-hook` |
