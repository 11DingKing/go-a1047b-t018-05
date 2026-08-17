# Arctic Cargo Server

Temperature-controlled cargo compartment management backend for an Arctic-express
shipping line. It coordinates five parties — cargo owner, slot dispatcher,
temperature monitoring officer, ship's chief officer and destination-port customs
specialist — across a 20-day high-latitude voyage where heat-sensitive goods
(energy storage cabinets, power batteries, photovoltaic components) must stay
within regulated temperature ranges.

The service is self-contained: it uses only the Go standard library, persists
state to a local JSON snapshot for crash recovery, and listens on port `51551`.

## Business rules implemented

- **Battery regulation**: battery-class cargo is held at 5–15 °C; a threshold
  breach opens a **level-3 alarm** (other cargo opens level 2).
- **30-minute response**: alarms must be acknowledged within 30 minutes; the
  background worker auto-escalates overdue alarms and notifies the cargo owner.
- **Optimistic concurrency**: the loading plan carries a version. The first
  dispatcher to save wins; a later save using a stale version receives a
  `409 Conflict` with the latest plan so it can reconfirm.
- **Slot rules**: battery cargo must be berthed adjacent to a cooling machine and
  isolated by hold section from photovoltaic cargo (隔舱).
- **Owner-confirmed adjustments**: any berth change requires the cargo owner's
  written confirmation before it is applied to the loading plan.
- **Sensor failover**: a sensor offline beyond 2 hours switches to the backup
  recorder and freezes acceptance for that period.
- **Continuity / dispute**: on recovery, backup readings backfill the gap; a gap
  over 4 hours transfers the cargo section to offline appraisal as disputed goods.
- **6-hourly cooling checks**: the chief officer confirms cooling-machine status;
  overdue sections are reported by the worker.
- **Customs clearance**: the destination-port specialist can clear a cargo only
  with a complete temperature record, no unresolved alarms, an online sensor and
  no pending slot adjustments.

## Project layout

```
cmd/arcticcargoserver/main.go   HTTP server entry point + config loading
internal/clock/clock.go         clock abstraction (real + fake) for deterministic tests
internal/domain/                domain model: cargo, slot, alarm, sensor, cooling
internal/store/store.go         concurrency-safe, file-backed in-memory repository
internal/service/service.go     application orchestration and business-rule enforcement
internal/worker/worker.go       background escalation, failover, cooling reminders, snapshots
internal/transport/http.go      JSON HTTP API (standard-library ServeMux)
```

## Build and run

```sh
go build -o arcticcargoserver ./cmd/arcticcargoserver
./arcticcargoserver            # listens on :51551, state in ./state.json
```

Override with environment variables or flags:

```sh
ARCTIC_LISTEN=:51551 ARCTIC_STATE=/var/lib/arctic/state.json ./arcticcargoserver
./arcticcargoserver -config /path/to/config.json
```

The bundled `config.json` sets `listen_addr`, `state_path` and
`worker_period_seconds`.

## Main HTTP API

| Method | Path | Description |
| ------ | ---- | ----------- |
| POST | `/cargo` | Declare cargo (owner, type, temp range, insurance) |
| GET  | `/cargo/{id}` | Fetch a cargo declaration |
| GET  | `/cargo` | List all declarations |
| POST | `/slots` | Register a hold slot (section, near-cooler) |
| POST | `/loading-plan/assign` | Assign a cargo to a slot (optimistic concurrency) |
| GET  | `/loading-plan` | Read the current loading plan |
| POST | `/sensors/threshold` | Set a per-cabinet monitoring threshold |
| POST | `/sensors/{id}/reading` | Submit a primary temperature reading |
| POST | `/sensors/{id}/offline` | Flag a sensor offline |
| POST | `/sensors/{id}/recover` | Backfill + continuity recovery from backup recorder |
| POST | `/alarms/{id}/ack` | Acknowledge an alarm |
| POST | `/alarms/{id}/resolve` | Resolve an acknowledged alarm |
| POST | `/cooling/confirm` | Chief-officer 6-hourly cooling confirmation |
| POST | `/adjustments` | Request a berth change (pending owner confirmation) |
| POST | `/adjustments/{id}/confirm` | Owner confirms a berth change |
| GET  | `/cargo/{id}/temperature-record` | Full reading history for customs |
| POST | `/customs/{cargoId}/clear` | Destination-port customs clearance |
| POST | `/worker/tick` | Run one background pass (observability/admin) |
| GET  | `/health` | Liveness probe |

A conflicting `POST /loading-plan/assign` returns `409` with the latest plan:

```json
{ "error": "loading plan: concurrency conflict...", "latest_plan": { "version": 1, ... } }
```

## Testing

```sh
go test -timeout=120s -count=1 ./...
```

Tests cover normal paths, error paths, state transitions, optimistic-concurrency
conflicts, sensor failover/dispute recovery, alarm escalation and idempotency,
without depending on any running external service.

## Docker

The multi-stage `Dockerfile` builds with the pinned `golang:1.26` image and ships
a minimal Alpine runtime. It supports native `amd64` and `arm64` builds via
`docker buildx`.

```sh
docker build -t arctic-cargo:1.26 .
docker run --rm -p 51551:51551 arctic-cargo:1.26
```

Multi-architecture build:

```sh
docker buildx build --platform linux/amd64,linux/arm64 -t arctic-cargo:1.26 .
```

Verify the running container:

```sh
curl -s http://localhost:51551/health
```
