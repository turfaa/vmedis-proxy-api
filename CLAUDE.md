# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Commands

```bash
go build ./...                            # Build all packages
go test ./...                             # Run all tests
go test ./rejecteddrug/ -run TestName     # Run a single test
go run . serve                            # Run the API server (listens on :8080)
make protoc                               # Regenerate kafkapb/*.pb.go from kafkapb/*.proto
```

There is no lint configuration; use `gofmt`/`go vet`.

Commit messages follow Conventional Commits (`feat:`, `fix:`, `chore:`, with optional scopes like `feat(drug): ...`). Pushes to `main` trigger automatic semver tagging, changelog generation, a Docker image publish to ghcr.io, and deployment (see `.github/workflows/`).

Pull request descriptions MUST follow the template in `.github/pull_request_template.md` — fill in every section (Summary, AI attribution, Changes, Verification, Notes). The AI attribution section is required: name the model(s) used, matching the commit `Co-Authored-By` trailer, or "None" if written entirely by hand.

## What this service is

A proxy in front of [Vmedis](https://vmedis.com), a pharmacy management web app. It scrapes/fetches data from Vmedis, dumps it into its own database, and serves it through a cleaner HTTP API plus scheduled jobs (Kafka consumers, email reports). All times are hardcoded to `Asia/Jakarta` with the `id_ID` locale (set in `main.go`); domain language is Indonesian pharmacy terminology (e.g. "stock opname" = inventory count).

## Architecture

Single binary with Cobra subcommands (`cmd/`): `serve` runs the HTTP API; `drugs`, `sales`, `procurements`, `stock-opnames`, `shifts`, `suppliers` have `dump` subcommands that fetch from Vmedis and write to the DB; `tokens refresh` keeps Vmedis session tokens alive; `drugs run-updated-drugs-consumer` runs the Kafka consumer; `reports send-to-iqvia` emails monthly reports; `reports generate-iqvia` writes the same report to an XLSX file instead. `journals smoke-test` creates, looks up and deletes a Rp1 test journal entry in vmedis, to check the journal write API after a deploy.

- **Configuration** (`cmd/root.go`): Viper, layered flags → `VMEDIS_*` env vars → YAML file from `./config/config.yaml` or `~/.vmedis-proxy-api/config.yaml` (see `config/config.yaml.example`). Config keys use underscores (`postgres_dsn`), flags use dashes (`--postgres-dsn`).
- **Dependency wiring** (`cmd/dependencies.go`): every shared dependency (DB, Redis, Vmedis client, services, handlers) is a lazily-initialized singleton behind an `atomic.Pointer` with a `getX()` accessor. New services/handlers get wired here.
- **Domain packages** (`drug`, `sale`, `procurement`, `stockopname`, `shift`, `supplier`, `rejecteddrug`, `journal`, `auth`) all follow the same file layout: `models.go` (API DTOs), `db.go` (GORM queries wrapped in a `Database` type), `service.go`, `handler.go` (Gin handlers, named `ApiHandler`), `commands.go` (entry points called by `cmd/`), optionally `cache.go` (Redis) and `consumer.go`/`producer.go` (Kafka).
- **Vmedis clients** (`vmedis/`): `v1` scrapes the Vmedis web UI — HTML parsed with goquery into structs via `vmedis` struct tags interpreted by `schema.go` and the `*_parser.go` files; authenticated by session-ID tokens stored in the DB and kept alive by `vmedis/v1/token` (provider/refresher/service); all requests go through a shared rate limiter. `v2` calls the Vmedis API gateway with encrypted payloads (`crypt.go`).
- **HTTP server** (`proxy/`): routes are declared in `proxy/api.go` under `/api/v1` (raw data) and `/api/v2` (backend-driven UI: the server returns display-ready components — tables, forms, option lists — built from the `cui` (common UI) package types, and the user's role changes the output, e.g. `drug/handler_v2.go` builds role-gated sections). New v2 endpoints should respond with `cui` types rather than raw data, so the frontend can render them generically. Responses are cached in Redis via gin-cache with a zstd-compressing store (`proxy/cache.go`).
- **Auth** (`auth/`): the `X-Email` request header identifies the user (no password); the Gin middleware resolves it to a role (`admin`, `staff`, `reseller`, `guest`) from the `users` table, defaulting to guest. Role checks happen in handlers, not in routing.
- **Database** (`database/`): GORM with Postgres (`postgres_dsn` set) or SQLite fallback. Schema is managed by `AutoMigrate` on startup — add new models to `database/models/` and register them in `database/db.go`.
- **Kafka** (`kafkapb/`, `drug/producer.go`, `drug/consumer.go`): drug updates are published as protobuf messages (topics `drug_vmedis_id.updated` and `drug_vmedis_code.updated`, declared in `drug/producer.go`); the consumer re-fetches full drug details from Vmedis and upserts them.
- **Telemetry** (`pkg2/telemetry`): OpenTelemetry traces and metrics, exported over OTLP/HTTP when `OTEL_EXPORTER_OTLP_ENDPOINT` is set (nothing is exported otherwise), plus `log/slog` JSON logs on stderr (`LOG_LEVEL`, `LOG_FORMAT=text` locally) that carry `trace_id`/`span_id`. Log with a context so lines carry the request's trace: `slog.InfoContext(ctx, ...)` or `telemetry.Printf(ctx, ...)` (error level when an arg is an `error`), not `log.Printf`; in a background goroutine started by a handler, capture `context.WithoutCancel(c.Request.Context())` first, never `c` itself. `cmd.Execute` sets it up and wraps every one-shot command in a root span that also stamps logs without a context; `serve` and the Kafka consumer (`longRunningCommands`) trace per request/message instead. One-shot runs export delta metrics and no runtime metrics; the collector adds the runs of each CronJob into one series. GORM logs through slog (failed and slow statements, parameterized). Panics are logged by `telemetry.GinRecovery`. Instrumented: HTTP server (`telemetry.HTTPHandler` + `GinMiddleware`, spans named by route, `X-Trace-Id` response header), Vmedis clients (`vmedis/internal/vmetrics`: client spans, `vmedis.requests` by outcome, rate-limiter wait), GORM (`database.Tracing`, statements without arguments, only under a traced context), Redis (only under a traced context: `telemetry.ChildOnly`; `db.query.text` is the command and its masked key from `telemetry.RedisStatementHook`, never values, so keep `redisotel.WithDBStatement(false)`; pass the request's context to Redis calls, including the gin-cache store via `RedisCacheAdapter.WithContext`), Kafka (trace context in message headers; consumer spans link to the producer), journal outcomes. Never record query arguments, session tokens or request bodies. Cluster side and dashboards: `docs/observability.md` in turfaa/deployments.

The HTTP API is documented in `docs/openapi.yaml` — keep it in sync when changing endpoints. The `docs` package embeds it (plus the Redoc page `docs/index.html`) and the server serves them at `/docs` and `/docs/openapi.yaml`.
