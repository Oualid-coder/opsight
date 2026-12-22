# Provider timeouts and slow responses

## Symptoms

- Provider calls take hundreds of milliseconds or seconds instead of tens of milliseconds.
- Worker logs show `retrying provider` with an `error` mentioning a deadline or a timeout.
- Codes arrive late; some go out on a fallback channel after the slow provider gave up.
- Worker throughput drops: every delivery holds a worker slot for the duration of the slow call.

## Metrics and queries

- p95 of provider calls: `histogram_quantile(0.95, sum by (le, provider) (rate(relay_send_duration_seconds_bucket[5m])))`
- Average call duration per provider: `sum by (provider) (rate(relay_send_duration_seconds_sum[1m])) / sum by (provider) (rate(relay_send_duration_seconds_count[1m]))`
- Calls ending in a transient error (timeouts are counted there): `sum by (provider) (rate(relay_send_attempts_total{outcome="transient_error"}[1m]))`
- Effect on users: `histogram_quantile(0.95, sum by (le) (rate(relay_delivery_latency_seconds_bucket[5m])))`

## Probable causes

The provider is slow rather than down: congestion on its side, a degraded route to an operator, or network latency between the worker and the provider. Each call is bounded by `SEND_TIMEOUT` (2 seconds). A call that exceeds it counts as a transient error, is retried up to 3 times with backoff, and five timeouts in a row open the circuit breaker. A provider that answers in 1.5 seconds never trips anything and simply makes everything slow: this is the worst case for throughput.

## Actions

1. Compare the providers with the p95 query: one slow provider or all of them. All of them points at the worker's network, not at a provider.
2. One slow provider: open a ticket with it and attach the duration graph.
3. If the backlog grows because slots are held (see "Queue backlog growing"), the worker can be scaled out, or the default channel switched away from the slow provider, by the platform owner.
4. Lowering `SEND_TIMEOUT` makes a slow provider fail faster and fall back sooner; it is a configuration change to review, with the risk of false timeouts.

## Verification

- The provider p95 is back to its baseline.
- No `retrying provider` line with a timeout error for 10 minutes.
- The end-to-end p95 is back under 1 second and the backlog is not growing.
