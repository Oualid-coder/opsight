# Rate limiter rejecting requests

## Symptoms

- Clients receive HTTP 429 (gRPC `RESOURCE_EXHAUSTED`) on `POST /v1/otp/send`.
- Alert `RateLimiterRejectionsSpike` (info) is pending or firing, with a `scope` label.
- API logs show `rate limited` lines with `scope=client` or `scope=phone` and a `retry_after`.
- One customer complains that "some users cannot get a code", or a single user says they are blocked after a few tries.

## Metrics and queries

- Rejections per scope: `sum by (scope) (rate(relay_rate_limited_total[5m]))`
- Share of traffic rejected: `sum(rate(relay_rate_limited_total[5m])) / (sum(rate(relay_otp_requests_total[5m])) + sum(rate(relay_rate_limited_total[5m])))`
- Accepted traffic: `sum(rate(relay_otp_requests_total[1m]))`
- Logs: `tail_logs` on `api` with `min_level=warn`, look for `rate limited`.

## Probable causes

Two token buckets protect the API. Per client: burst of 60, refilled at 5 per second. Per phone number: burst of 3, one more every 20 seconds. `scope=phone` rejections are normally a user asking for codes again and again, or a retry loop in a client application. `scope=client` rejections mean a whole tenant exceeds 5 requests per second: a legitimate peak, a batch job, a bug that loops, or abuse. The limiter fails closed: if its DynamoDB table is unreachable, sends fail with an internal error rather than a 429.

## Actions

1. Read the `scope`. For `phone`, nothing is wrong with the platform: the limit protects the user and our SMS bill.
2. For `client`, identify the tenant in the API logs (`client_id` on the `otp queued` lines around the rejections) and contact its owner.
3. If the peak is legitimate and agreed, the limits are configuration (`RATE_LIMIT_CLIENT_BURST`, `RATE_LIMIT_CLIENT_PER_SECOND`): changing them is a reviewed configuration change, not an incident action.
4. If the pattern looks like abuse (sequential numbers, premium prefixes), follow the SMS pumping runbook instead of raising limits.
5. Never disable the limiter to make the 429s go away.

## Verification

- `sum by (scope) (rate(relay_rate_limited_total[5m]))` is back under 1 per second.
- The tenant confirms its clients retry with backoff and honour `retry_after`.
- The `RateLimiterRejectionsSpike` alert resolves.
