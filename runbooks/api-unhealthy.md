# API down or unhealthy

## Symptoms

- Clients get connection errors or HTTP 502/503 from the load balancer on both send and verify.
- `list_services` shows the `api` container unhealthy, restarting or exited.
- Prometheus cannot scrape the API: `up{job="relay-api"}` is 0.
- The API logs end with `api stopped` and an error, or show a start-up failure about configuration.

## Metrics and queries

- API scraped: `up{job="relay-api"}`
- Accepted requests at zero: `sum(rate(relay_otp_requests_total[1m]))`
- Container state and health: `list_services`
- Last lines before it stopped: `tail_logs` on `api` (`api started`, `api shutting down`, `api stopped`).
- Dependencies it waits for at start-up: `list_services` for `dynamodb`, `elasticmq`, `keycloak`.

## Probable causes

The API refuses to start when its configuration is unsafe or incomplete: no `OIDC_ISSUER` without an explicit `AUTH_DISABLED=true`, a missing or too short `OTP_HASH_KEY`, inconsistent fraud thresholds. It also fails when a dependency it needs at start-up is missing (table or queue not found and `BOOTSTRAP_LOCAL` off). A running API that turns unhealthy is usually out of memory or file descriptors, or blocked on a dependency.

## Actions

1. Read the last log lines: a start-up failure names the variable or the dependency at fault.
2. Configuration error after a deployment: the deployer fixes the configuration or rolls back. Never paste secret values in the incident channel.
3. Dependency missing: restore the dependency first (see "DynamoDB slow or throttled" or "Identity provider unreachable").
4. Crash loop without a clear message: keep the logs, roll back to the previous version, investigate afterwards.
5. On shutdown the API drains in-flight requests; a restart during traffic is safe but clients see errors for a few seconds.

## Verification

- `list_services` shows `api` running and healthy; `up{job="relay-api"}` is 1.
- The logs show `api started` with the expected `queue_backend` and `auth=true`.
- `sum(rate(relay_otp_requests_total[1m]))` is back to its usual level.
