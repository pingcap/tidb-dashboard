# Dashboard token key rotation and session revocation

This procedure covers action-token signing keys and session keys. It does not
rotate OIDC client secrets, upstream database credentials, or persistent SSO data
encryption keys.

## Action tokens

Download, profiling, and similar action tokens have a maximum lifetime of 24 hours.
Each Dashboard process generates its own signing key and rotates it every 24 hours
on the next token signing or verification request. No background task is required.

The previous key remains available until 24 hours after its scheduled rotation
time. A delayed request does not extend this deadline. Existing tokens keep their
original expiration time; rotation does not extend them. Only HS256 is accepted.
The process retains at most two keys, and generates fresh random keys on restart.
This does not add token sharing across processes.

For emergency invalidation of action tokens, replace every hosting process. A
Dashboard service stop/start inside a running host does not reset this
package-level key. When Dashboard is embedded in PD, this means restarting the
hosting PD processes according to the deployment's maintenance procedure. Account
for PD availability and quorum before restarting hosts. Existing action links will
stop working; users must generate new links after signing in again if necessary.

## Manually revoke all sessions

Session keys sign session JWTs and encrypt their embedded user data. There is no
per-session denylist or live key-reload API. This procedure revokes sessions for
the replaced key; it does not disable the user's underlying login credentials.

1. Identify every serving Dashboard process and its managed configuration. Check
   whether `DASHBOARD_SESSION_SECRET` is unset/empty or explicitly configured,
   without displaying its value. Arrange a maintenance window: users will need to
   sign in again, and an embedded deployment may require PD process restarts.
2. If a fixed `DASHBOARD_SESSION_SECRET` is configured, generate a replacement in
   the approved secret store and update the managed environment configuration.
   The application requires **exactly 32 raw bytes** and does not decode hex or
   base64. A practical ASCII value is 32 cryptographically random characters from
   a 64-character alphabet (192 bits of entropy). A 64-character hex encoding of
   32 bytes is not a valid value. Do not put keys in source control, shell history,
   process arguments, logs, or review evidence.
3. Replace/restart every serving host process with the updated configuration.
   Environment changes do not affect running services. If the variable is
   unset/empty, each recreated authentication service generates a fresh random
   session key; a full host replacement also resets action-token keys. If a fixed
   key is configured, **restarting with the same value does not revoke sessions**.
4. Complete the verification below for every serving process. During a rolling
   replacement, old processes can still accept old sessions. Treat revocation as
   complete only after all old processes have been removed from service.
5. Record the rollout, affected processes, secret version identifier (if managed),
   and verification results. Never record the key or bearer tokens. If a key was
   suspected to be compromised, do not restore it during rollback; use another
   fresh key instead.

### Verify revocation

Before the change, retain one valid test session securely and confirm that it can
access the protected, read-only `GET /dashboard/api/info/whoami` endpoint. Adjust
the Dashboard URL prefix for the deployment. Do not use the public `/info/info`
endpoint, which does not require authentication.

After the change, send that old session as an `Authorization: Bearer ...` header
and confirm HTTP 401 from every serving process. Sign in through the normal login
flow and confirm that a fresh session receives HTTP 200 from the same endpoint.
If only a load balancer is reachable, additionally verify that all old process
instances have left service; a single successful rejection does not prove that
every backend was replaced. Keep tokens out of access logs and command history.

Changing the environment session key does not rotate sharing-code keys, SQL
passwords, or IdP credentials. A valid independent login method may establish a
new session. Address compromised upstream credentials separately. Do not delete
or replace `dbek.bin` as part of this procedure: it protects persistent SSO data
and requires a separate migration plan.

## Local verification

The tests use fake times for action-token rotation and real session JWT middleware
with a test authenticator. They verify rotation grace periods, fixed key retirement
deadlines, expiration, algorithm restrictions, concurrent access, and rejection of
old session tokens after a key replacement. They also demonstrate that a restart
with an unchanged fixed session key preserves sessions.

```sh
go test ./pkg/apiserver/utils ./pkg/apiserver/user -run 'TestActionToken|TestSessionKey' -count=1
go test -race ./pkg/apiserver/utils ./pkg/apiserver/user -run 'TestActionToken|TestSessionKey' -count=1
```

These tests do not change production keys or replace the deployment verification
above.
