# Deliveries failing on every channel

## Symptoms

- Alert `DeliveriesFailingOnEveryChannel` (critical) is pending or firing.
- Users do not receive any code, on any channel. Support tickets say "I never got my code".
- Worker logs show `message left for redelivery` after a chain of `falling back to next channel` lines that goes through sms, whatsapp and email.
- The API still answers 200 on send: requests are accepted and queued, they are just not delivered.

## Metrics and queries

- Messages for which every channel failed: `increase(relay_delivery_failures_total[5m])`
- Breaker state of all providers: `max by (provider) (relay_breaker_state)` (several at 1 is the signature)
- Accepted versus delivered: `sum(rate(relay_otp_requests_total[1m]))` against `sum(rate(relay_otp_delivered_total[1m]))`
- Failed calls per provider: `sum by (provider) (rate(relay_send_attempts_total{outcome="transient_error"}[1m]))`
- Logs: `tail_logs` on `worker` with `min_level=warn`.

## Probable causes

All three providers fail at the same time. Independent simultaneous outages are unlikely, so look for what they share: the worker's outbound network (DNS, egress proxy, NAT), an expired secret used for every provider, or a bad deployment of the worker. The messages are not lost: the delivery claim is released and each message becomes visible in the queue again after the 30 second visibility timeout, until the OTP expires (10 minutes).

## Actions

1. Treat it as a user-facing incident: declare it and page the on-call owner of the worker.
2. Check what changed: a deployment of the worker in the last hour, a rotation of provider credentials, a network change.
3. Check the worker's outbound connectivity from the platform side (egress, DNS resolution of the provider hosts).
4. If a recent deployment is the suspect, roll it back.
5. Keep in mind that an OTP older than 10 minutes is dropped at delivery (`delivery dropped: otp expired`): users will have to ask for a new code once the incident is over.

## Verification

- `increase(relay_delivery_failures_total[5m])` returns to 0.
- At least one provider breaker is closed and `sum(rate(relay_otp_delivered_total[1m]))` matches the request rate again.
- No new `message left for redelivery` line in the worker logs for 5 minutes.
- The backlog is draining: see the runbook "Queue backlog growing".
