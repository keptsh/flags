# kept/flags

Self-hosted feature flags and A/B experiments with deterministic percentage rollouts.

**Replaces: Amazon CloudWatch Evidently (retired October 17, 2025)**

Part of [kept](https://github.com/keptsh) — open source that doesn't get shut down.

## How it works

A flag has named variations (any JSON value), a default variation, optional per-entity overrides and
an optional percentage split. Evaluating a flag for an entity id returns, in order: the default if the
flag is disabled, the override if the entity has one, otherwise the split bucket. Buckets are
`FNV-1a-64("<flag>/<entity_id>") mod 10000`, so the same entity always gets the same variation and
rollouts are stable without storing assignments.

An experiment watches one flag. While it is running, every `/evaluate` of that flag counts as an
evaluation for the variation served, and events you report (`purchase`, `click`, with an optional
numeric value) are attributed to the entity's variation. Results show per-variation evaluation counts
and per-event count, sum and mean. Everything is stored in `$KEPT_DATA/flags.json`.

## Quick start

```sh
# Docker
docker build -t kept-flags .
docker run -p 8083:8083 -v flags-data:/data kept-flags

# Go (1.22+)
go run .

curl -X POST localhost:8083/flags -d '{
  "name": "new-checkout",
  "variations": [{"name": "off", "value": false}, {"name": "on", "value": true}],
  "default_variation": "off",
  "splits": [{"variation": "off", "weight": 90}, {"variation": "on", "weight": 10}],
  "overrides": {"qa-user": "on"}
}'
curl -X POST localhost:8083/evaluate -d '{"flag": "new-checkout", "entity_id": "user-42"}'
# {"flag":"new-checkout","entity_id":"user-42","variation":"off","value":false,"reason":"split"}

curl -X POST localhost:8083/experiments -d '{"name": "checkout-test", "flag": "new-checkout"}'
curl -X POST localhost:8083/experiments/checkout-test/events -d '{"entity_id": "user-42", "event": "purchase", "value": 19.99}'
curl localhost:8083/experiments/checkout-test/results
```

## API

| Method | Path | Body | Description |
|---|---|---|---|
| GET | `/healthz` | | `{"ok":true,"service":"flags","version":"0.1.0"}` (never needs a key) |
| GET | `/flags` | | List flags |
| POST | `/flags` | flag | Create (409 if it exists) |
| GET | `/flags/{name}` | | Get one flag |
| PUT | `/flags/{name}` | flag | Create or replace |
| DELETE | `/flags/{name}` | | Delete (409 while an experiment uses it) |
| POST | `/evaluate` | `{"flag", "entity_id"}` | Variation, value and reason (`disabled`, `override`, `split`, `default`) |
| GET | `/experiments` | | List experiments |
| POST | `/experiments` | `{"name", "flag", "description"?}` | Create; starts `running` |
| GET | `/experiments/{name}` | | Raw experiment with counts |
| DELETE | `/experiments/{name}` | | Delete |
| POST | `/experiments/{name}/start` · `/stop` | | Start or stop counting |
| POST | `/experiments/{name}/events` | `{"entity_id", "event", "value"?}` or `{"events": [...]}` | Record outcomes (value defaults to 1) |
| GET | `/experiments/{name}/results` | | Per-variation evaluations and event count/sum/mean |

Flag fields: `name`, `description`, `enabled` (default `true`), `variations` (`[{name, value}]`, at least
one), `default_variation` (default: first variation), `splits` (`[{variation, weight}]`, weights in
percent adding up to 100; omit to serve the default to everyone), `overrides` (`{entity_id: variation}`).
Names match `[A-Za-z0-9._-]{1,128}`. Errors are `{"error": "message"}` with a 4xx/5xx status.

Note: evaluation counts are per call, not unique entities.

## Configuration

| Variable | Default | Description |
|---|---|---|
| `PORT` | `8083` | Listen port |
| `KEPT_API_KEY` | (unset) | If set, every route except `/healthz` needs `Authorization: Bearer <key>` |
| `KEPT_DATA` | `./data` | Data directory holding `flags.json` (`/data` in the container) |

## Licence

AGPL-3.0-or-later. See [LICENSE](LICENSE).
