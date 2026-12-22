# SMS pumping suspected (fraud checks blocking)

## Symptoms

- A burst of send requests towards numbers that follow each other, or towards unusual international prefixes (`+881`, `+882`, `+883`, `+979`).
- Clients receive HTTP 400 "additional verification required" (challenge) or HTTP 403 "request blocked".
- API logs show `fraud check` warnings with a `decision`, a `score` and `reasons` such as `risky_prefix`, `sequential_numbers` or `abnormal_volume`.
- The provider bill or the send volume of one tenant jumps without a matching rise in successful verifications.

## Metrics and queries

- Decisions of the fraud check: `sum by (decision, scorer) (rate(relay_fraud_decisions_total[5m]))`
- Blocks and challenges only: `sum by (decision) (increase(relay_fraud_decisions_total{decision!="allow"}[15m]))`
- Codes sent but never verified, the signature of pumping: `sum(rate(relay_otp_verifications_total{result="ok"}[15m])) / sum(rate(relay_otp_requests_total[15m]))`
- Volume: `sum(rate(relay_otp_requests_total[1m]))`
- Logs: `tail_logs` on `api` with `min_level=warn`, look for `fraud check`.

## Probable causes

SMS pumping, also called artificially inflated traffic: someone triggers codes towards numbers they earn money on, usually by walking through a range of premium or satellite numbers through a sign-up form of one of our tenants. The heuristic scorer adds three signals: risky prefix (0.5), burst towards neighbouring numbers (0.6, then 0.9), abnormal volume for the client (0.5). A score of 0.5 challenges, 0.8 blocks. A legitimate campaign of a tenant can also trip the volume signal.

## Actions

1. Identify the tenant (`client_id`) and the number ranges from the `fraud check` lines. Phone numbers are masked in the logs: work with the prefix.
2. Contact the tenant: the entry point is almost always an unprotected form on their side. Ask for a CAPTCHA or a proof of human before the send.
3. If the traffic is clearly fraudulent and ongoing, the platform owner can suspend the tenant's client at the identity provider; this is a decision for a human.
4. If a legitimate tenant is being challenged or blocked, review the thresholds (`FRAUD_*`) as a planned configuration change, with the data of the false positive.
5. Report the cost of the messages already sent to billing.

## Verification

- `sum by (decision) (rate(relay_fraud_decisions_total{decision!="allow"}[5m]))` is back to zero.
- The ratio of successful verifications to requests is back to its usual level.
- No new `fraud check` warning for the tenant for 15 minutes.
