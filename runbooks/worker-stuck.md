# Worker stuck or not consuming

## Symptoms

- No code is delivered at all, yet the API accepts requests normally.
- `list_services` shows the `worker` container paused, exited, restarting or unhealthy.
- The worker logs are silent: no `otp delivered` line for minutes while `otp queued` lines keep appearing in the API logs.
- Prometheus cannot scrape the worker: `up{job="relay-worker"}` is 0.

## Metrics and queries

- Worker scraped: `up{job="relay-worker"}`
- Deliveries stopped: `sum(rate(relay_otp_delivered_total[1m]))` at 0 or absent while `sum(rate(relay_otp_requests_total[1m]))` is above 0
- Backlog building up: `sum(relay_otp_requests_total) - sum(relay_otp_delivered_total)`
- Container state and health: `list_services`
- Last words of the worker: `tail_logs` on `worker` (look for `worker shutting down`, `worker stopped`, `sqs receive failed`).

## Probable causes

The worker process is frozen (paused container, deadlock, CPU starvation), has crashed and is not restarted, or runs but cannot reach the queue (`sqs receive failed` in a loop: queue endpoint down, credentials, network). A worker killed mid-delivery leaves its claims held for the 30 second lease; another worker takes over after that, so a single dead instance among several only delays a few messages.

## Actions

1. Look at the container state with `list_services` and at the last log lines.
2. Paused or frozen: the platform owner resumes or restarts the worker container. This is an action for a human with access to the platform; opsight cannot do it.
3. Crashed: read the last log lines for the cause (`worker stopped` with an error, a panic) before restarting, and keep them for the post-mortem.
4. `sqs receive failed`: check the queue service and the worker's credentials rather than the worker itself.
5. After recovery the backlog drains by itself; OTPs older than 10 minutes are dropped as expired.

## Verification

- `up{job="relay-worker"}` is 1 and `list_services` shows the worker running and healthy.
- `otp delivered` lines are back in the worker logs.
- `sum(rate(relay_otp_delivered_total[1m]))` is above the request rate while the backlog drains, then equal to it.
