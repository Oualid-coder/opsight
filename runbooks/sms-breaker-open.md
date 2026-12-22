# SMS circuit breaker open

## Symptoms

- Alert `ProviderCircuitBreakerOpen` is pending or firing with `provider="fake-sms"`.
- Users still receive their code, but on WhatsApp or e-mail instead of a text message.
- Worker logs show `circuit breaker state changed` with `to=open`, then many `provider skipped: circuit breaker open` and `falling back to next channel` lines with `from=sms`.
- Delivery latency stays close to normal: an open breaker short-circuits the dead provider instead of waiting for it.

## Metrics and queries

- Breaker state per provider (0 closed, 1 open, 2 half-open): `max by (provider) (relay_breaker_state)`
- How often it opened recently: `increase(relay_breaker_transitions_total{provider="fake-sms",to="open"}[15m])`
- Calls short-circuited while open: `rate(relay_breaker_rejections_total{provider="fake-sms"}[1m])`
- Where the traffic went: `sum by (from, to) (rate(relay_channel_fallbacks_total[1m]))`
- Logs: `tail_logs` on `worker` with `min_level=warn`.

## Probable causes

The breaker opens after 5 consecutive transient failures of the SMS provider and stays open for a 10 second cooldown, then lets a single probe through (half-open). A breaker that reopens again and again means the provider is still down: provider outage, expired provider credentials, a network path to the provider that is broken, or a fault injected on purpose (`fake provider faults changed` in the worker logs with `down=true`).

## Actions

1. Confirm the outage on the provider side (status page, provider support) before touching anything: the breaker is doing its job and traffic is already falling back.
2. Check that the fallback channel is healthy (see the runbook "Fallback channel saturated"). If WhatsApp is failing too, escalate: deliveries will start failing on every channel.
3. Do not restart the worker to "reset" the breaker: its state is in memory and a restart only sends 5 more calls per worker to a dead provider.
4. If the outage lasts, tell support that codes arrive on another channel, and consider switching the default channel preference for new requests.
5. If a fault was injected for a test, ask whoever ran it to remove it.

## Verification

- `max by (provider) (relay_breaker_state)` is back to 0 for `fake-sms`.
- The worker logs show `circuit breaker state changed` with `to=closed`.
- `rate(relay_otp_delivered_total{channel="sms"}[1m])` is above zero again and `rate(relay_channel_fallbacks_total{from="sms"}[1m])` falls back to zero.
- The `ProviderCircuitBreakerOpen` alert resolves.
