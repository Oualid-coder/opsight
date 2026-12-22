# Identity provider unreachable

## Symptoms

- Every client is rejected with HTTP 401, including clients holding a token they just obtained, or clients cannot obtain a token at all.
- API logs show `unauthenticated request` with a `reason` about fetching keys: the JWKS endpoint cannot be reached, or the key id of the token is unknown.
- `list_services` shows `keycloak` unhealthy, restarting or exited.
- It often starts right after a restart of the API or a key rotation on the identity provider.

## Metrics and queries

- Container state: `list_services`, services `keycloak` and `api`.
- Logs: `tail_logs` on `api` with `min_level=warn`; `tail_logs` on `keycloak` for its own errors.
- Accepted traffic at zero for all tenants: `sum(rate(relay_otp_requests_total[5m]))`
- There is no metric for authentication failures.

## Probable causes

The API validates token signatures with the provider's public keys (JWKS). The keys are fetched lazily, cached, and fetched again when a token carries an unknown key id. While the cache is warm the API survives a short provider outage; after an API restart, or after the provider rotated its signing key, the API must reach the JWKS endpoint and fails every request if it cannot. Causes: the provider is down or still starting, the JWKS URL (`OIDC_JWKS_URL`) is wrong, or the network between the API and the provider is cut.

## Actions

1. Check the provider's health and its logs. If it is starting, wait for it to be healthy: the API recovers by itself at the next request.
2. If the provider is down, its owner restarts it. Tokens already issued remain valid for five minutes at most.
3. If the provider is healthy, check the JWKS URL configured on the API and the network path between them.
4. After a key rotation, no action is needed: the unknown key id triggers a refresh.
5. Do not disable authentication to restore service.

## Verification

- `list_services` shows `keycloak` running and healthy.
- A fresh token is accepted: `otp queued` lines are back in the API logs.
- No `unauthenticated request` line mentioning keys for 5 minutes.
