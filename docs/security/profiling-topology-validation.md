# Diagnostic target validation

Manual profiling validation incorporates the target checks and lifecycle-safe
request admission from commit `00a29170` (PR #2032). Profiling and log search share
the topology lookup and validation implementation; log-search checks and
profiling redirect restrictions extend that original change.

Manual profiling and log-search creation or retry validate each target's node
kind, host, and diagnostic port against current server-side topology before
enqueueing work. Successful discovery returning an empty topology or unknown
targets, as well as invalid addresses or unsupported node kinds, is rejected with
HTTP 400. Rejected requests do not change existing collections or persisted
log-search task states.

Profiling uses `status_port` for TiDB, TiKV, TiFlash, TiCDC, and TiProxy, and `port`
for PD, TSO, and scheduling. Log search uses `status_port` for TiDB and TiProxy,
and `port` for the other components. PD uses each member's first client URL, as
the instance selector does. No additional health-state requirement is introduced.

The whole validation request shares a two-second discovery budget, with at most
one lookup per requested node kind. PD member discovery uses the members API
without extra health or start-time queries. Cancellation aborts validation.

Failed or timed-out discovery permits targets of the affected node kind and emits
a warning. Each failed kind is looked up and warned about at most once per
request. Other kinds with successful lookups remain validated, including cached
results after the discovery budget expires. Once the budget expires, kinds not
yet looked up also use this fallback. Cancellation or expiry of the caller's
request does not use the fallback.

Warnings include the node kind, requested endpoints, discovery timeout, and
lookup error. Manual profiling also includes the caller's user and remote
address when available.

Manual profiling requests check the service lifecycle before enqueueing and
return HTTP 503 if it is stopping. A blocked admission wait observes service
cancellation. The queue is initialized synchronously and stays open after its
consumer stops, avoiding initialization and send/close races. Admitted requests
retain the existing five-second result wait. If a manual request arrives before
the service receives its first dynamic configuration, it returns HTTP 503 and
the service continues waiting for configuration.

Log search admits one retry per task group at a time. An overlapping retry or
a retry that cannot reserve the group in the scheduler returns HTTP 400 before
changing stored results. A failed transaction releases the reservation.

This compatibility fallback is best-effort hardening, not a complete SSRF
boundary: topology-based target restrictions are unavailable for affected kinds
while discovery is failing. Profiling redirect restrictions remain in force.

Profiling HTTP clients reject redirects. The heap collector requires successful
HTTP responses. For remote TiKV and TiFlash heap profiles, jeprof reads
`.curlrc` and accepts a direct curl command in `URL_FETCHER` (for example,
`curl -s --max-time 30` or `/usr/bin/curl -s`). Redirect settings are overridden.
Wrappers and other download tools are rejected before fetching. For TiKV with
cluster TLS, Dashboard supplies its own curl command as before. Local profile
rendering ignores `URL_FETCHER`.

If the optional local `c++filt` tool is missing or fails, jeprof uses the
downloaded symbols directly. Other clients retain their existing redirect
behavior. Ordinary reverse proxies that forward requests without returning HTTP
redirects are unaffected, provided their advertised endpoint is in topology.

Existing log-search permissions, SQL/TiProxy connectivity, automatic profiling
target selection, result downloads, and Prometheus queries are unchanged. No
proxy mapping, deployment-mode switch, or new permission requirement is added.
