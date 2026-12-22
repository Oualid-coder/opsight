# DynamoDB slow or throttled

## Symptoms

- `POST /v1/otp/send` and `POST /v1/otp/verify` answer slowly or with HTTP 500 (`INTERNAL`).
- API logs show `request failed` with a cause mentioning the store, a timeout or `ProvisionedThroughputExceededException`.
- Worker logs show `record attempt failed` or `release delivery failed`, and deliveries slow down although providers answer quickly.
- The rate limiter starts failing sends: it reads and writes its buckets in the same table and fails closed.

## Metrics and queries

- There is no DynamoDB metric in Prometheus. Use the indirect signals below, and the cloud console (throttled requests, latency, consumed capacity) for the direct ones.
- End-to-end p95 against provider p95: `histogram_quantile(0.95, sum by (le) (rate(relay_delivery_latency_seconds_bucket[5m])))` and `histogram_quantile(0.95, sum by (le, provider) (rate(relay_send_duration_seconds_bucket[5m])))`. Slow end to end with fast providers points at storage or queue.
- Accepted requests dropping while clients keep calling: `sum(rate(relay_otp_requests_total[1m]))`
- Logs: `tail_logs` on `api` and on `worker` with `min_level=warn`.

## Probable causes

Every use case goes through the single table: creating the OTP, the conditional writes of verification, the delivery claim, the rate-limit buckets. Slowness comes from throttling (on-demand tables throttle when traffic more than doubles its previous peak quickly), a regional incident, a network problem between the service and the endpoint, or a hot key. Request ids are random UUIDs, so a hot partition is unlikely for OTP items; rate-limit buckets of one very active client (`RL#client#...`) are the usual hot key.

## Actions

1. Confirm in the cloud console: throttled read or write requests and latency of the table.
2. If one client's bucket is the hot key, the traffic of that client is the cause: see "Rate limiter rejecting requests" and the SMS pumping runbook.
3. If the table is throttled by a legitimate traffic jump, on-demand capacity adapts within minutes; a provisioned table needs its capacity raised, which is a change for the table owner.
4. If it is a provider-side incident of the database service, follow its status page; there is nothing to fix in relay.
5. Do not bypass the rate limiter or the conditional writes to "save calls": correctness depends on them.

## Verification

- No new `request failed`, `record attempt failed` or `release delivery failed` line for 10 minutes.
- Send and verify answer in their usual time and HTTP 500 are gone.
- The end-to-end p95 is back to its baseline.
