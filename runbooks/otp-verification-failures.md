# Spike of failed verifications

## Symptoms

- The share of verifications answering `invalid`, `expired` or `too_many_attempts` rises.
- Users say "the code does not work" although they received one.
- API logs show many `otp verification` lines with a `result` other than `ok`.
- Sends look normal: the problem is on the verify side.

## Metrics and queries

- Verification outcomes: `sum by (result) (rate(relay_otp_verifications_total[5m]))`
- Success ratio: `sum(rate(relay_otp_verifications_total{result="ok"}[5m])) / sum(rate(relay_otp_verifications_total[5m]))`
- Guessing in progress: `sum(rate(relay_otp_verifications_total{result="too_many_attempts"}[5m]))`
- Late codes that explain `expired`: `histogram_quantile(0.95, sum by (le) (rate(relay_delivery_latency_seconds_bucket[5m])))`
- Logs: `tail_logs` on `api`, look for `otp verification`.

## Probable causes

`expired`: codes arrive after their 10 minute lifetime, or close to it, because of a delivery delay. `invalid`: wrong code, a code already used (codes are single use), a request id that belongs to another client, or a user typing the code of an older request after asking twice. `too_many_attempts`: more than 5 tries on one request, either a confused user or someone guessing; the attempt is counted before the comparison, so parallel guesses cannot bypass the cap. A change of `OTP_HASH_KEY` between the send and the verification also turns every pending code into `invalid`.

## Actions

1. Split by result with the first query.
2. Mostly `expired`: this is a delivery latency problem; follow "High p95 delivery latency".
3. Mostly `too_many_attempts` from one tenant: likely guessing through that tenant's application; tell the tenant and see the fraud runbook.
4. Everything `invalid` right after a deployment of the API: check whether the hash key changed; pending codes cannot be recovered, users must ask for a new one.
5. `invalid` for one tenant only: check that the tenant verifies with the same client that sent the request.

## Verification

- The success ratio of verifications is back to its usual level.
- `too_many_attempts` is back near zero.
- A test send followed by a verification with the right code returns `ok`.
