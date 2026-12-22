# Manual profiling target validation

Manual profiling start requests check the node kind, host, and profiling port
against server-side topology before enqueueing a collection. The mapping follows
the instance selector: TiDB, TiKV, TiFlash, TiCDC, and TiProxy use `status_port`;
PD, TSO, and scheduling use `port`. PD uses each member's first client URL, as the
topology API does. No additional health-state requirement is introduced.

An unknown target, including a successful lookup returning an empty list, is
rejected with HTTP 400 and a message asking the caller to refresh the instance
list. Existing collections are not cancelled by a rejected request. Scripts that
previously supplied targets absent from the UI topology must use supported
endpoints instead. A proxy endpoint represented in topology remains eligible.

The whole request shares a two-second topology lookup budget across component
kinds, with at most one lookup per requested kind. PD member discovery uses the
members API without health or start-time queries. The deadline applies to PD HTTP
and etcd requests; the shared clients' defaults are not changed.

For compatibility, failed or timed-out lookups permit manual collection for that
component kind and emit a warning through the existing logging system. The warning
includes the user when available, remote address, kind, requested endpoints,
timeout, and lookup error. A failed lookup does not disable checks of other kinds
whose lookups succeeded. Invalid host syntax, ports, and node kinds remain rejected.
Cancelling the caller's request aborts validation instead of using the fallback.
Manual requests check the existing service lifecycle before admission and return
HTTP 503 if the service is already stopping. A blocked admission wait also observes
service cancellation. The queue is initialized synchronously and stays open when
its consumer stops, avoiding initialization and send/close races. Topology lookup
retains its caller context and two-second budget; admitted requests retain the
existing five-second result wait. Background collection cancellation is unchanged.

This is best-effort hardening, not a complete SSRF boundary: persistent lookup
failures leave affected targets unrestricted by topology. No cache, deployment-mode
switch, proxy mapping, or external alerting integration is introduced.

Automatic profiling, log search, existing profiling result queries and downloads,
Prometheus queries, and HTTP redirect behavior are unchanged. HTTP redirect
restrictions and heap-fetcher hardening remain separate work items.
