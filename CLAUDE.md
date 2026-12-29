# Prism: notes for Claude Code

## Releases

**Before creating any GitHub release**, you MUST query GitHub for the current latest release:

```sh
gh release list --repo Beacon-Stack/prism --limit 5
```

Use the actual latest version from GitHub to determine the next version number. **Never rely on local `git tag`** — local tags can be out of sync with GitHub.

## GitHub

All `gh` commands MUST target `Beacon-Stack/prism`:

```sh
gh <command> --repo Beacon-Stack/prism
```

## Branching

**Always work on a feature branch** — never commit directly to `main`. Create a branch before starting new work:

```sh
git checkout -b feat/my-feature
```

Merge to `main` via PR or fast-forward after work is complete and tests pass.

## Code Quality

- Run `make check` before every push: lint, dead-code checks, type-check and frontend tests.
- Comments say what the code does and why, not how it got that way; history belongs in the commit message.
- `web/ui/src/shared/` is a copy of the `web-shared` repo. Change it there, not here.
- SQL lives in `internal/db/queries/sqlite/`; run `make generate` after changing it.
- The Docker image builds with the Go version in `docker/Dockerfile`. After `go get`, check the `go` line in `go.mod` didn't move past it.
- One logical unit per commit.
- Frontend tests: `cd web/ui && npm test` must pass before pushing frontend changes.

## Metrics

`GET /metrics` serves Prometheus metrics, behind the same access gate as the API: a local caller gets in, any other needs the API key (`X-Api-Key`, or `?apikey=`).

- The figures every Beacon app has (`beacon_*`: requests, log lines, database, notifications, Pulse connection) come from `pulse/pkg/metrics`. Prism's own are `prism_*`.
- What is read from the database or a service when Prometheus asks is in `internal/appmetrics`, as are the counters fed by the event bus. Its SQL is `internal/db/queries/sqlite/metrics.sql`.
- Calls to other systems (indexers, download clients, TMDB) are counted where they are made: the service has an `Instrument` method, called once from `cmd/prism/main.go`, and reports through `internal/instrument`. Scheduled tasks are in `internal/scheduler/metrics.go`; a job returns an error to have its run counted as failed.

Rules for a new metric:

- Label values come from a small fixed set. Never a title, path, release name, search, user, address or error text. A free-text column goes through `oneOf`, which turns anything unexpected into `other`.
- Something set up in Prism is labelled by id, and only its `prism_..._info` metric carries the name. Its settings are never exposed: they hold passwords and addresses.
- A count of rows is a gauge, because rows are pruned and go with their movie. A `_total` only goes up, so count the event itself.
- A scrape calls nothing outside Prism. Health comes from the last check that ran.
- Durations are in seconds, sizes in bytes, and `_timestamp_seconds` is Unix time.
