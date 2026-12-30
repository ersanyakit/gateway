# Sweep Operations Runbook

Auto-sweeps remain durable `sweep_jobs`; the planner only groups eligible jobs and records metadata. Execution still passes through ledger hold, outbound transaction, signer, fee/resource and reconciliation gates.

## Planning Rules

- Batch only jobs with the same merchant, chain, asset/token, reserve wallet and source policy key.
- Use chain capabilities before assigning a batch. Bitcoin can be planned as a batch; EVM, Solana and TRON default to individual execution unless an operator enables a chain-specific batching implementation.
- Do not batch pending, succeeded or active processing jobs. Batch metadata is assigned only to pending or failed jobs.
- Respect policy thresholds before planning: minimum sweep amount, dust amount, max fee estimate and minimum native gas balance for token sweeps.

## Gas Funding

Token sweeps that need native gas use linked parent state on `sweep_jobs`:

- `prefund_last_attempt_at` gates duplicate funding broadcasts inside `SWEEP_PREFUND_RETRY_AFTER`.
- `prefund_attempts` and `prefund_max_attempts` enforce a retry limit.
- When prefund attempts hit the limit, `operator_action` becomes `review_gas_funding`.
- Funding and the later sweep remain under the same wallet/chain claim policy, so the same wallet cannot be funded and swept by competing workers.

## Broadcast and confirmation

Native sweeps use the deposit's gross amount less a network fee estimate. The transfer is limited to that deposit even when the wallet has received additional installments. The ledger hold covers the gross principal. The outbound record stores the net amount used for verification. The operator must fund reserve liquidity for fees and reconcile any difference between estimated and actual costs.

After broadcast, `processing` with a nonempty `sweep_tx_hash` means the job is waiting for network confirmation. The worker checks that transaction directly. It does not rebroadcast or release funds during the wait. A matching confirmed transfer commits the success event, outbound finalization and hold release together. A confirmed failure keeps the hold and opens a reconciliation case. Check the existing hash and resolve the case before recovering funds.

## Operator Recovery

Broadcast-uncertain jobs must not retry blindly. They move to dead-letter with `operator_action=reconcile_broadcast` and a scoped reconciliation job. The operator must inspect chain outcome and then choose one recovery action:

- `retry`: chain evidence shows no broadcast landed; the job returns to failed with `next_run_at`.
- `mark_success`: chain evidence confirms the sweep or replacement transaction; the job records the tx hash and succeeds.
- `preserve_hold`: outcome remains uncertain; keep the ledger hold and dead-letter state.
- `release_hold`: evidence proves no spend happened and the ledger hold can be released through the ledger recovery path.

## Verification

Run:

- `go test -p=1 -count=1 ./services/sweeps ./repositories`
- `go test -p=1 -count=1 ./services/database ./services/dbmigrations`

Production readiness still requires `GATEWAY_DB_MIGRATION_VERSION` to match `dbmigrations.LatestID()` and `services/database.VerifySchema` to pass.

## On-chain Fee Quotes

Native transfers preserve the requested recipient amount and require a separate native balance for network fees. Native sweeps deduct a fee budget from the source balance. Token quantities remain in token units; fees and Solana account rent are paid in the chain's native asset.

- EVM execution uses RPC gas price and `eth_estimateGas` for the actual native/token call. The same gas limit is passed to Trust Wallet Core or custody signing, and signed gas settings and sender are checked before broadcast. Arbitrum's estimate includes L1 posting gas. Base and Unichain additionally query the GasPriceOracle for L1 data fee upper bounds and operator fees.
- Solana queries `getFeeForMessage` for the transaction message and blockhash. SPL transfers also query rent exemption when a destination ATA must be created. An account lookup failure is not treated as proof that an ATA is absent.
- Bitcoin fetches the node's two-block fee estimate from the Esplora `/fee-estimates` API, rounds up to sat/vB, and checks configured floor/cap policies. Trust Wallet Core receives that same rate and calculates transaction weight and change. Preflight sizing is conservative.
- TRON simulates token transfers with `estimateenergy`, falling back to `triggerconstantcontract`, and applies current chain Energy prices plus a 20% buffer within the configured fee cap. Native sends query current Bandwidth prices/resources and destination activation costs. Bandwidth sizing includes the result allowance. Free/shared Bandwidth and contract Energy sharing are conservatively not assumed; token preflight reserves the Energy burn ceiling plus Bandwidth. Sweeps may leave unused budget on the source wallet.

Missing fee quotes stop execution; a configured static fee is not substituted. Prefund thresholds/amounts remain operator funding policy, rather than fee quotes. Admin native recover and sweep previews use the same on-chain quote path with source, destination and gross amount; a missing destination or failed quote is reported instead of showing a fictitious transferable amount.

These are pre-broadcast budgets, not final receipt expenses. Deposit credit and withdrawal ledger entries still record principal amounts; this change does not add a separate realized network-fee ledger or charge those fees to merchants. Final fee reconciliation and the policy for who bears that cost remain separate accounting work. Validate provider availability, fee caps, custody adapters and finality on each configured network before production rollout.
