# Deposit Finality Boundary

An open payment page triggers checks for the selected address and asset. Closing the last tab stops those checks. For a missed transfer or a static address, submit the known transaction hash for verification. The deposit service commits the verified receipt and settlement together. Deposit processing consumes durable chain facts during single-transaction recovery and retries.

## Lifecycle

1. The verifier checks confirmed status, positive amount, registered asset, recipient wallet ownership, and non-internal source ownership before persisting a chain fact.
2. A deposit lifecycle record is written with the chain fact event id as the stable idempotency key.
3. Unknown addresses and unrelated chain activity never enter the durable deposit pipeline.
4. Checkout can reserve a transfer before finality. Deposits recovered by hash can remain `pending` or `confirming` until chain-specific finality is met.
5. Finalized deposits emit `deposit.finalized.v1` through the money event outbox.

## Finality Rule

The deposit boundary uses the same chain-specific confirmation requirements as the rest of the money core:

- Bitcoin: 3 confirmations by default
- Solana: 1 confirmation by default
- TRON: 20 confirmations by default
- EVM/default chains: 12 confirmations by default

Environment-specific overrides can still use `CHAIN_<id>_CONFIRMATIONS`, `<CHAIN_NAME>_CONFIRMATIONS`, or `FINALITY_CONFIRMATIONS_DEFAULT`.

## Safety Rule

The deposit worker rechecks asset support and same-merchant custody movement before old or replayed facts can create transaction or ledger state. Pre-finality deposits must not mark payments paid, post available ledger entries, enqueue merchant webhooks, or schedule sweep jobs. Those state changes require finalized deposit input and are handled by later payment, ledger, webhook, and sweep boundaries.
