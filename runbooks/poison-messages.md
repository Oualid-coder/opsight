# Malformed messages in the queue

## Symptoms

- Worker logs show `dropping malformed message` errors.
- The dead-letter queue receives messages, or the same message is received again and again.
- A small, constant number of requests is never delivered while everything else works.
- It starts right after a deployment of the API or of the worker.

## Metrics and queries

- There is no metric for malformed messages: `tail_logs` on `worker` with `min_level=error`.
- Requests accepted but not delivered: `sum(increase(relay_otp_requests_total[30m])) - sum(increase(relay_otp_delivered_total[30m]))`
- Deliveries failing for another reason (to rule it out): `increase(relay_delivery_failures_total[30m])`
- Versions running: `list_services` (image of `api` and `worker`).

## Probable causes

The API and the worker disagree on the message format: one of them was deployed with a change of the delivery message and the other was not, or a rollback left messages of the new format in the queue. Other producers writing to the same queue by mistake give the same result. The worker logs a malformed message and acknowledges it, so it is not retried forever; in the Lambda deployment it is reported as handled for the same reason. The request behind a dropped message is never delivered: the user has to ask for a new code.

## Actions

1. Check whether the API and the worker run the same version, and what was deployed last.
2. If a format change is the cause, finish or roll back the deployment so that both sides agree.
3. Inspect the dead-letter queue with the queue's own tools to see the payloads; one-time codes travel in the message, so do not copy payloads into tickets or chat.
4. If another producer writes to the queue, fix its configuration and restrict the queue's access policy.
5. Affected users cannot be recovered automatically: their request is gone, a new send is needed.

## Verification

- No new `dropping malformed message` line for 15 minutes.
- Accepted and delivered counts match again over a 30 minute window.
- The dead-letter queue stops growing.
