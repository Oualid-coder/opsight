# Clients rejected with 401: expired or invalid tokens

## Symptoms

- One or several clients receive HTTP 401 (gRPC `UNAUTHENTICATED`) on every call.
- API logs show `unauthenticated request` with a `reason`: `missing bearer token`, a token that `is expired`, a wrong audience, a wrong issuer or a signature error.
- Accepted requests drop for the affected tenant while the others are fine.
- The health check and the metrics endpoint still answer: they do not need a token.

## Metrics and queries

- There is no dedicated metric for authentication failures: the signal is in the logs.
- Logs: `tail_logs` on `api` with `min_level=warn`, read the `reason` of the `unauthenticated request` lines.
- Accepted traffic falling: `sum(rate(relay_otp_requests_total[5m]))`
- Is the identity provider up: `list_services`, service `keycloak`.

## Probable causes

Access tokens live five minutes. A client that caches its token longer than that, or does not refresh it before expiry, is rejected until it asks for a new one. Other reasons, each with its own `reason` text: a token minted for another API of the same realm (audience is not `relay-api`), a token from another realm or environment (issuer mismatch), a clock far ahead or behind on the client or the API host, or a client that sends no `Authorization` header at all after a faulty release.

## Actions

1. Read the `reason`. It tells which of the causes applies.
2. Expired tokens for one tenant: the fix is on the client side. Ask its owner to request a new token with the client credentials grant and to refresh before the five minute expiry.
3. Wrong audience or issuer: the client uses the wrong client configuration or environment; point it to the right token endpoint.
4. Expired tokens for every tenant at once: suspect the API host's clock or the identity provider, and follow "Identity provider unreachable".
5. Never set `AUTH_DISABLED=true` to work around it: it makes the API trust the client id in the request body.

## Verification

- No new `unauthenticated request` line for the tenant for 5 minutes.
- The tenant's requests are accepted again (`otp queued` lines with its `client_id`).
- `sum(rate(relay_otp_requests_total[5m]))` is back to its usual level.
