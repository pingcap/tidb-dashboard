# TiDB Dashboard UI

## Arch

![ui arch](./ui_arch.png)

## Requirements

- Node >= 22.0.0
- [use corepack](https://www.totaltypescript.com/how-to-use-corepack): `corepack enable && corepack enable npm`

## Run

### Dev

1. `pnpm i`
1. `pnpm dev`

> Note:
>
> You can run `pnpm dev:op`, `pnpm dev:clinic-op`, `pnpm dev:clinic-cloud` only to start a specific dashboard variant, while `pnpm dev` starts all of them.
>
> For the Clinic variants, copy `.env.development` to `.env.local` in the variant folder to override the environment variables, and add `TARGET_VARIANT_DASHBOARD_PATH` to the `.env.local` file. e.g. `cp .env.development .env.local` in `packages/tidb-dashboard-for-clinic-cloud` to override the environment variables for clinic-cloud.
>
> Before starting `pnpm dev:clinic-op` and `pnpm dev:clinic-cloud`, you need to start clinic ui.

The OP frontend uses same-origin API URLs in both development and production.
For `pnpm dev:op`, the development server forwards `/dashboard/api` requests to
`REACT_APP_DASHBOARD_API_URL` (default: `http://127.0.0.1:12333`). This variable
selects the proxy's backend, not a browser-facing API origin. Diagnostic report
pages are still served locally, while their data requests use the proxy.

The OP development server listens on `127.0.0.1` by default. For remote
development, explicitly set `DASHBOARD_DEV_HOST` to the desired interface.
The OP builder reads `.env.development` and process environment variables.
It does not load `.env.local`. Run the following command from `ui/` to select a different backend.

```bash
REACT_APP_DASHBOARD_API_URL=http://127.0.0.1:12334 pnpm dev:op
```

The development proxy is not included in production assets. Production reverse
proxies should serve the UI and API under the same origin and configured public
path prefix; the Dashboard API does not grant cross-origin browser access.

Run the focused development-proxy tests with
`node --test packages/tidb-dashboard-for-op/tests/dev-proxy.test.cjs` from `ui/`.

### Build

1. `pnpm i`
1. `pnpm build`
