# Provider failure rate above 20%

## Symptoms

- Alert `ProviderHighFailureRate` is pending or firing for one provider.
- The provider is not fully down: some calls succeed, so the circuit breaker may stay closed or flap between closed and open.
- Worker logs show many `retrying provider` lines with an `attempt` number and a `backoff`, for the same provider.
- Codes arrive, but later than usual, because each failed call costs a backoff.

## Metrics and queries

- Share of failed calls per provider: `sum by (provider) (rate(relay_send_attempts_total{outcome="transient_error"}[2m])) / sum by (provider) (rate(relay_send_attempts_total[2m]))`
- Retries per provider: `sum by (provider) (rate(relay_send_retries_total[1m]))`
- Calls by outcome: `sum by (provider, outcome) (rate(relay_send_attempts_total[1m]))`
- Breaker flapping: `increase(relay_breaker_transitions_total[10m])`
- Logs: `tail_logs` on `worker`, look for `retrying provider` and the `error` field.

## Probable causes

A degraded provider that answers 5xx part of the time: partial outage, throttling on the provider side because we exceed our contracted throughput, one bad region or route among several. Transient errors are retried up to 3 calls per provider with exponential backoff (100 ms to 2 s); only 5 failures in a row open the breaker, so a 30 to 60% error rate can last a long time without opening it.

## Actions

1. Read the `error` field of the `retrying provider` lines to tell throttling (429, quota) from server errors (5xx).
2. If the provider throttles us, look at our send rate (`sum(rate(relay_otp_requests_total[1m]))`) and ask whether a client is sending an unusual volume; see the runbook on SMS pumping.
3. If it is a provider incident, open a ticket with the provider and attach the failure-rate graph.
4. If latency becomes a problem for users, consider routing new requests to another channel until the provider recovers.
5. Do not raise `SEND_MAX_ATTEMPTS`: more retries against a degraded provider make its situation and our latency worse.

## Verification

- The failure ratio is back under 5% for 10 minutes.
- `sum by (provider) (rate(relay_send_retries_total[1m]))` is back to its baseline.
- The `ProviderHighFailureRate` alert resolves and no breaker transition happens for 10 minutes.
