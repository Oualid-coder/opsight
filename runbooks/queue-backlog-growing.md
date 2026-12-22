# Queue backlog growing

## Symptoms

- Codes arrive late, by tens of seconds or minutes, although providers look healthy.
- Accepted requests outpace deliveries for several minutes.
- The request-to-delivery latency climbs steadily instead of spiking.
- No provider alert is firing; the worker may log nothing unusual at all.

## Metrics and queries

- Estimated backlog (accepted and not yet delivered): `sum(relay_otp_requests_total) - sum(relay_otp_delivered_total)`
- Its trend: `sum(rate(relay_otp_requests_total[2m])) - sum(rate(relay_otp_delivered_total[2m]))` (positive means it grows)
- Time spent waiting: `histogram_quantile(0.95, sum by (le) (rate(relay_delivery_latency_seconds_bucket[5m])))`
- Is the worker scraped and alive: `up{job="relay-worker"}`
- There is no direct queue-depth metric in Prometheus. The queue service exposes the exact figure (`ApproximateNumberOfMessages`), outside of opsight's reach.

## Probable causes

The workers consume slower than the API produces: a traffic peak above worker capacity, too few worker instances, a slow provider that keeps every delivery busy for longer (check `relay_send_duration_seconds`), or a worker that stopped consuming (see "Worker stuck or not consuming"). A backlog can also be the tail of a past incident that is draining.

## Actions

1. Decide which case it is: traffic up (request rate above its usual level), or consumption down (delivery rate under its usual level).
2. Traffic up: check whether it is legitimate (a customer launch) or abuse (see the SMS pumping runbook). If legitimate, scale the worker out.
3. Consumption down with a slow provider: follow "Provider timeouts and slow responses".
4. Consumption at zero: follow "Worker stuck or not consuming".
5. Remember that OTPs expire after 10 minutes: a backlog older than that delivers nothing useful, users must ask again.

## Verification

- `sum(rate(relay_otp_requests_total[2m])) - sum(rate(relay_otp_delivered_total[2m]))` is zero or negative (draining).
- The p95 request-to-delivery latency is back under one second.
- The estimated backlog stops growing and comes back to its usual level.
