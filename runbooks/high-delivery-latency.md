# High p95 delivery latency

## Symptoms

- The p95 of the request-to-delivery latency is above its objective (1 second) for more than 5 minutes.
- Users say the code "takes a long time to arrive" but it does arrive.
- The Grafana dashboard "relay - OTP delivery" shows the latency panel climbing.
- There may be no error at all in the logs.

## Metrics and queries

- p95 end to end: `histogram_quantile(0.95, sum by (le) (rate(relay_delivery_latency_seconds_bucket[5m])))`
- p95 of the provider call alone: `histogram_quantile(0.95, sum by (le, provider) (rate(relay_send_duration_seconds_bucket[5m])))`
- Retries, which add backoff: `sum by (provider) (rate(relay_send_retries_total[1m]))`
- Fallbacks, which add a second provider call: `sum(rate(relay_channel_fallbacks_total[1m]))`
- Backlog trend: `sum(rate(relay_otp_requests_total[2m])) - sum(rate(relay_otp_delivered_total[2m]))`

## Probable causes

The end-to-end latency is queue wait plus provider calls plus retries and fallbacks. Compare the two p95 figures. If the provider p95 is high, a provider is slow. If the provider p95 is normal and the end-to-end p95 is high, the time is spent before the call: queue wait (backlog, not enough workers) or slow storage (DynamoDB). If retries or fallbacks are up, a provider is failing and each failure costs a backoff of 100 ms to 2 s.

## Actions

1. Run the two p95 queries and decide which side is slow: provider call or everything before it.
2. Slow provider: follow "Provider timeouts and slow responses".
3. Backlog: follow "Queue backlog growing".
4. Retries and fallbacks: follow "Provider failure rate above 20%" or "SMS circuit breaker open".
5. Neither: suspect storage and follow "DynamoDB slow or throttled".

## Verification

- The end-to-end p95 is back under 1 second for 10 minutes.
- The provider p95 is back to its baseline (tens of milliseconds for the fake providers).
- Retry and fallback rates are back to their baseline.
