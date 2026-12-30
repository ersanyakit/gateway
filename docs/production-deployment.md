# Production deployment

One Linux server runs PostgreSQL, the gateway, the signer and Caddy. The gateway supports a single process. Files referenced here are in `deploy/` and `scripts/`.

## Signer

`cmd/gateway-signer` holds the wallet seed. The gateway sends it unsigned transactions over an HMAC-authenticated API and never sees the seed. The signer decodes each transaction and signs only a plain native or token transfer whose destination and amount match the request, from a gateway wallet path, on an allowed network. It rejects contract calls, token approvals, extra instructions and message signing. Every decision is one JSON log line.

Limits of this protection:

- Someone who controls the gateway can still request valid transfers. `SIGNER_MAX_NATIVE_AMOUNTS` and `SIGNER_MAX_TOKEN_AMOUNTS` cap each transaction, and `SIGNER_DAILY_AMOUNTS` caps the total per asset over 24 hours. With `SIGNER_REQUIRE_LIMITS=true` an asset without a limit is refused. The limits bound a loss but do not prevent one, so keep only operating funds in these wallets.
- Sweeps and gas prefunds count toward the daily total. The signer stores totals in `/var/lib/gateway-signer/state.json` and will not sign if it cannot write them. If a legitimate payout is refused, raise the limit and restart the signer.
- For sweeps with the amount `max`, the signer uses the amount in the transaction.
- A captured request can be replayed for 30 seconds and yields a signature for the same transaction.
- The seed is a file on the server. A hardware module or a custody provider that speaks the same protocol gives stronger protection.

Create a **new** seed for production. A seed that has been in a development `.env` must not hold customer funds. Write it down offline before the first deposit. Nobody can recover the wallets without it.

## Install

1. Create the users `gateway`, `gateway-signer` and `gateway-backup`.
2. Build on the same Linux version with `scripts/build_wallet_core.sh`, then `go build -o gateway .`, `go build -o gateway-db ./cmd/gateway-db` and `go build -o gateway-signer ./cmd/gateway-signer`.
3. Copy `gateway`, `gateway-db`, `views/` and `scripts/` to `/opt/gateway`, and `gateway-signer` to `/opt/gateway-signer`.
4. Fill `/etc/gateway/gateway.env` from `deploy/gateway.env.sample` and `/etc/gateway-signer/signer.env` from `deploy/signer.env.sample`. Write the seed to `/etc/gateway-signer/mnemonic` and the shared secret to `/etc/gateway-signer/hmac`. Make all four files `root:root` with mode `600`.
5. Install the units from `deploy/systemd` and start `gateway-signer`.
6. Run `gateway-db migrate` and `gateway-db verify` with the target `DATABASE_URL`, then `./gateway -check-production`. It must report every network.
7. Start `gateway`. Put your host name in `deploy/caddy/Caddyfile` and start Caddy. The gateway listens on loopback only.
8. Register the production callback `https://<host>/auth/oidc/callback` with the identity provider.

`CHECKOUT_TRUSTED_PROXY_CIDRS=127.0.0.1/32` is required behind Caddy. Without it every visitor shares the proxy's address, which breaks API key IP allowlists and makes all visitors share one rate limit.

## Network providers

Configure paid RPC endpoints with `CHAIN_<id>_RPC_URLS`. Public endpoints limit requests and rarely offer `trace_transaction`. Direct transfers are recorded without traces. Internal native transfers through contracts need a provider that has them.

## Backups

`gateway-backup.timer` runs `scripts/db_backup.sh` every hour. `/etc/gateway-backup/backup.env` sets `BACKUP_DATABASE_URL` without a password, `PGPASSFILE`, and `BACKUP_COPY_COMMAND`, a program that copies the file to another machine. A backup that stays on the same server does not survive the loss of that server.

The database backup does not contain `MASTER_KEY` or the seed. Store both separately. Without `MASTER_KEY` the stored merchant secrets cannot be read.

Run a restore drill before launch and every month. It uses a temporary database and removes it afterwards:

```sh
DRILL_SERVER_URL=postgres://gateway_drill@127.0.0.1/postgres \
DRILL_SOURCE_URL=postgres://gateway_backup@127.0.0.1/gateway \
GATEWAY_DB_COMMAND=/opt/gateway/gateway-db \
/opt/gateway/scripts/db_restore_drill.sh /var/backups/gateway/<file>.dump
```

## Alerts

Run Prometheus with `deploy/prometheus/prometheus.yaml` and `gateway-alerts.yaml`. Store the `METRICS_BEARER_TOKEN` value in `/etc/prometheus/gateway-metrics-token`. Connect an Alertmanager that reaches the person on duty and stop the gateway once to confirm that `GatewayDown` arrives. Prometheus on the same server cannot report the loss of that server, so add an outside check of the public address.

## First real transactions

Before opening a network to merchants, do these with a small amount on that network and record the transaction hashes:

1. Pay an invoice and keep the pay page open until the transfer reaches the required confirmations and the payment shows `paid`. Closing the last tab stops automatic address checks. Reopen a payable checkout to resume them.
2. Send to a static address. Submit the network and transaction hash through signed `POST /api/v1/transaction/rescan` and verify the credit. Static addresses receive no automatic checks.
3. Confirm that the merchant server received both webhooks and accepted the signature.
4. Withdraw to an outside address and wait for the final status.
5. Refund part of the payment.
6. Compare the merchant balance with the chain. The treasury pays network fees, so it needs a small reserve of the native coin. **Admin > Vault** shows commissions less network fees per asset. A negative native amount is the top-up the treasuries need. A merchant cannot claim a transfer to its treasury as a deposit. An operator rescan does credit it, so never rescan a top-up.

Then open with a few merchants, one or two networks and low withdrawal limits, and reconcile every day. See [launch readiness](controlled-launch-readiness.md).
