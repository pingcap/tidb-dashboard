# Dashboard access to NG Monitoring

Dashboard requires a local policy to reach NG Monitoring (NGM). Without
a valid policy, NGM-backed views are unavailable. Other Dashboard features
can still start. Configure the policy before updating an existing Dashboard.

Set `--ngm-config=/etc/dashboard/ngm.json` for the standalone server or
`TIDB_DASHBOARD_NGM_CONFIG=/etc/dashboard/ngm.json` in the process environment
for standalone or embedded Dashboard. The flag takes precedence. Keep policy-file symlinks inside their parent directory. In embedded
mode confirm that the PD binary includes this Dashboard version and the PD
process has access to the file and keys on each host. Use bare `host:port`
entries matching the advertised address in both address lists. Use brackets
for IPv6 addresses. URLs are rejected when loading the policy.

```json
{
  "targets": ["ngm.example.internal:12020"],
  "ca": "/etc/dashboard/ngm-server-ca.pem",
  "read_cert": "/etc/dashboard/ngm-reader.pem",
  "read_key": "/etc/dashboard/ngm-reader-key.pem",
  "write_cert": "/etc/dashboard/ngm-writer.pem",
  "write_key": "/etc/dashboard/ngm-writer-key.pem"
}
```

Use exact advertised host and port strings. The host must match the server
certificate SAN. The two certificates need different keys and distinct CNs
matching NGM's `reader-cn` and `writer-cn`. Limit policy changes and private
key access to the deployment owner and service account. Restart the hosting
process after changing credentials or the policy.

Dashboard prefers an allowed `mtls-v1` target and verifies the server against
`ca`. A failed TLS connection does not trigger a plaintext retry. A separate
client connection pool handles configuration POST requests. User-facing
permissions, login and the download action token continue to be enforced by
Dashboard. Match the generated `request_id` in both services for configuration
changes. The actor is a pseudonym. A shared-session identifier helps correlate
requests from that session but cannot identify the person using it.

## Upgrade and recovery

1. Inventory NGM addresses, monitor clients and rollback artifacts. Upgrade
   Dashboard first. Old NGM servers require an explicit temporary exception.
   For example, a policy for a single old instance may contain only the
   following fields. Substitute an approved UTC expiry.

   ```json
   {
     "legacy_addresses": ["old.example.internal:12020"],
     "legacy_until": "2026-01-01T00:00:00Z"
   }
   ```

   The example is expired. An active exception allows the old HTTP protocol
   including the old topology token when present. Restrict network access
   during migration. The same address cannot belong to both sets.
2. Configure NGM's HTTPS listener, collector TLS, identity mapping and
   monitoring clients. Move the address to `targets` when replacing the old
   server. Coordinate the Dashboard restart with this change. A single
   instance at an unchanged address can be unavailable during cutover.
3. Check NGM status, live Top SQL, profile downloads and an authorized
   configuration update. Remove remaining legacy entries, restart and
   verify that the old credentials no longer work.
4. To roll back, restore the old server with its old settings, authorize
   only that address for the rollback window and verify data before
   restoring the old Dashboard. Restore its original command line and
   environment too. Remove `--ngm-config` and `TIDB_DASHBOARD_NGM_CONFIG`
   before starting the old binary. It rejects the new command-line flag.
   Never run an old Dashboard against an NGM instance that requires client certificates.
