# Fallback channel saturated

## Symptoms

- SMS has been failing for a while and WhatsApp, which absorbs its traffic, starts failing or slowing down too.
- Worker logs show `falling back to next channel` with `from=whatsapp` and `to=email`: the second fallback is in use.
- A growing share of codes is delivered by e-mail, the slowest and least-read channel.
- Messaging costs shift: the fallback channel is billed at a different price.

## Metrics and queries

- Fallbacks by hop: `sum by (from, to) (rate(relay_channel_fallbacks_total[1m]))`
- Deliveries by channel: `sum by (channel) (rate(relay_otp_delivered_total[1m]))`
- Health of the fallback provider: `sum by (provider, outcome) (rate(relay_send_attempts_total{provider="fake-whatsapp"}[1m]))`
- Its breaker: `max by (provider) (relay_breaker_state)`
- Its latency: `histogram_quantile(0.95, sum by (le, provider) (rate(relay_send_duration_seconds_bucket[5m])))`

## Probable causes

The fallback order is sms, then whatsapp, then email, starting at the preferred channel. When the first provider is down, the second receives its normal traffic plus all the redirected traffic, often several times its usual volume. It can throttle us, exceed its contracted quota or slow down. Each provider has its own circuit breaker, so the cascade is contained, but the end of the chain is e-mail, and after it there is nothing: messages are requeued.

## Actions

1. Confirm the cascade with the fallback query: traffic on the `whatsapp` to `email` hop is the signal.
2. Check the quota and the throttling limits of the fallback provider with its owner; a temporary quota raise is a commercial action.
3. Work on the root cause: the first provider. See "SMS circuit breaker open".
4. If the third channel also degrades, prepare for "Deliveries failing on every channel" and declare an incident early.
5. Tell support which channel users should look at.

## Verification

- `sum by (from, to) (rate(relay_channel_fallbacks_total[1m]))` is back to zero on every hop.
- Deliveries are back on the preferred channel.
- Every breaker is closed and no delivery failed on all channels in the meantime (`increase(relay_delivery_failures_total[30m])` is 0).
