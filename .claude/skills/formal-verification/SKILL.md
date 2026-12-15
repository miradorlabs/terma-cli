---
name: formal-verification
description: Run TLA+ and Go property checks for auth, routing, history, relay, spool, session or update changes.
---

Run `tests/formal/affected.sh --git origin/main`. Run each match in a large Boat sandbox.

- `tla:<area>` → `tests/formal/run.sh --local <area>`
- `property:<pkg>` → `TERMA_ENV=dev go test <pkg>`

For failures, see `tests/formal/README.md`. Check `statechart` traces against Go. Advance the sync commit only when the model matches.
