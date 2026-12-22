# Users report a missing or duplicated code

## Symptoms

- A user or a tenant reports that a code never arrived although the API returned a `request_id`.
- Or the opposite: a user received the same code twice, possibly on two channels.
- Nothing is alerting; the report concerns a few requests, not the whole traffic.
- Worker logs for the request show `delivery skipped: already sent`, `delivery dropped: otp expired` or `delivery dropped: otp not found`.

## Metrics and queries

- Messages dropped or redelivered are visible in logs, not in a dedicated metric: `tail_logs` on `worker`, then search the lines for the `request_id` given by the tenant.
- Global health at the time of the report: `sum(rate(relay_otp_delivered_total[5m]))` against `sum(rate(relay_otp_requests_total[5m]))`
- Deliveries that failed on every channel: `increase(relay_delivery_failures_total[30m])`
- Fallbacks around that time (the code may have gone to another channel): `sum by (from, to) (increase(relay_channel_fallbacks_total[30m]))`

## Probable causes

Missing code: the delivery was still queued when the OTP expired (10 minutes) and was dropped; or it was delivered on a fallback channel the user did not look at; or the provider accepted the message and the operator never delivered it, which relay cannot see. Duplicated code: the queue delivers at least once. A duplicate message normally finds the OTP already `sent` and is skipped. The remaining window is a worker that died after the provider call and before recording it: the lease expires after 30 seconds, another worker sends again, and only the provider's idempotency key (the request id) can prevent the second message.

## Actions

1. Ask for the `request_id` and the time. Without it, the logs cannot be searched: phone numbers are masked.
2. Read the worker lines for that request: delivered on which channel, skipped, or dropped.
3. Delivered on a fallback channel: explain it to the tenant; check why the preferred channel was unavailable at that time.
4. Dropped as expired: look for a backlog or an outage at that time and follow the matching runbook.
5. Delivered once by relay and never received: it is a provider or operator issue; open a ticket with the provider with the request id.
6. Duplicated: check for a worker restart or crash within the minute before, and check that the provider honours the idempotency key.

## Verification

- The tenant confirms a new request is delivered once, on the expected channel.
- No `delivery dropped` line for recent requests.
- No unexplained worker restart in `list_services` around the time of the report.
