# Metrics missing or Prometheus scrape failing

## Symptoms

- Dashboards are empty or flat, and queries return no series.
- `up` is 0 for a job, or the job is missing from the result.
- Alerts stop firing altogether, including during a known incident.
- `list_services` shows `prometheus` or `grafana` unhealthy, or the scraped service down.

## Metrics and queries

- Scrape health per job: `up`
- Scrape duration and size: `scrape_duration_seconds`, `scrape_samples_scraped`
- Age of the last sample of a key series: `time() - timestamp(relay_breaker_state)`
- Container state: `list_services`, services `prometheus`, `grafana`, `api`, `worker`.
- Logs: `tail_logs` on `prometheus`.

## Probable causes

Either the target is down (then the application runbooks apply: "API down or unhealthy", "Worker stuck or not consuming"), or the monitoring itself is broken: Prometheus down or restarting, a scrape configuration pointing at the wrong address or port after a change, or a rule file that fails to load, which disables every alert. A counter that never incremented since the last restart has no series at all: `relay_rate_limited_total` returns nothing until the first rejection, which is normal and not an outage.

## Actions

1. Run `up`. A job at 0 with a healthy container means a scrape problem (address, port, network); a job at 0 with a down container means an application incident.
2. If Prometheus is down, its owner restarts it; local history survives a restart only if its storage is persistent.
3. If alerts are missing, check the Prometheus logs for a rule loading error.
4. While blind, use logs (`tail_logs`) and container state (`list_services`) to assess the services, and say explicitly in the incident channel that metrics are unavailable.
5. An empty result for a counter is not proof of a problem: check `up` before concluding.

## Verification

- `up` is 1 for `relay-api` and `relay-worker`.
- `time() - timestamp(relay_breaker_state)` is under 15 seconds (the scrape interval is 5 seconds).
- The dashboard panels show data again and a test alert rule evaluates.
