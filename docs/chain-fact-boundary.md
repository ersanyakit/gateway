# Checkout deposit discovery and chain facts

## When a wallet is watched

Gateway starts a `CheckoutWatcher` for each registered chain. It checks an address every five seconds while the hosted pay page is open with a selected network, deposit address and asset, and less often in the background when no page is open. The checkout WebSocket subscribes to the open page's selection. Tabs on the same server share a watch for the same session and selection. If the socket is unavailable, a pay-page request to `/checkout/:token/status.json` with `X-Checkout-Watch: 1` requests one check. An ordinary status request only reads the payment state and can process expiry.

The watcher reloads the stored session before a check. The last socket disconnecting ends the subscription. A changed selection, cancellation or final outcome also stops that watch. Discovery ends at the original payment deadline. Reopening an eligible checkout returns it to the five-second interval. An invoice without a selected network and asset has no address to check.

### Background checks

The background part of the watcher needs no browser. Every ten seconds it checks up to 20 overdue addresses per chain, two at a time:

| Address | Checked for | Effect of a verified transfer |
| --- | --- | --- |
| Payable checkout with a selected asset | Up to 7 days after its last update | Settles the payment under the same rules as an open page |
| Expired or canceled checkout | 24 hours after it closed | Records the deposit. The payment stays closed and needs a manual decision |
| Static address | As long as it is among the newest 2,000 of its chain | Records the deposit and emits the transaction events |

The interval depends on the age of the address: 30 seconds in the first hour, 5 minutes in the first day, then 15 minutes. With many addresses or a slow provider the real interval is longer. Checks run in this process only, so a stopped gateway checks nothing. After a long outage, reconcile by transaction hash. Wallets created through the wallet-provider API are not checked in the background.

There is no global block scanner. Checkout discovery maintains no persistent cursor and inserts no rows into `blocks` or `chain_states`. Deposits at closed checkouts and static addresses go through the transaction rescan path, which can record canonical block evidence. It can read a provider's head and check the block or slot containing a candidate transaction. A verified receipt retains its block number and hash. Existing historical data and independent recovery paths are preserved.

## Provider requests

Each check considers up to 10 distinct candidate hashes. Queries use the server's stored payment selection. Providers see the public address and relevant token or mint. Use trusted endpoints for both discovery and verification.

| Network | Candidate lookup | Optional discovery override |
| --- | --- | --- |
| Bitcoin | First page of Esplora address transactions, confirmed positive outputs only | `CHAIN_0_WATCH_INDEX_URL` ending in the Esplora API base, usually `/api` |
| TRON and Nile | TronGrid-compatible incoming account transactions or TRC-20 transfers filtered by contract | `CHAIN_99999998_WATCH_INDEX_URL` or `CHAIN_99999997_WATCH_INDEX_URL` at the service root, before `/v1` |
| Solana | Finalized signatures for the SOL address or up to 10 token accounts owned by that address for the selected SPL mint | Use the regular `SOLANA_RPC_URLS` or `CHAIN_99999999_RPC_URLS` |
| Ethereum, Base, Arbitrum, BNB Chain, Unichain and Avalanche | SQD Portal dataset filtered by destination for direct native transfers, or by contract and recipient topic for token logs | `CHAIN_<id>_WATCH_INDEX_URL` at the dataset root, such as `https://portal.sqd.dev/datasets/ethereum-mainnet` |
| Chiliz and Spicy | Blockscout account API using `txlist` or `tokentx` for the selected address | `CHAIN_88888_WATCH_INDEX_URL` or `CHAIN_88882_WATCH_INDEX_URL` including the API path, usually `/api` |

By default, ERC-20 discovery first tries `eth_getLogs` on the chain RPC with the selected contract, `Transfer` signature and recipient topic. A provider error can trigger a lookup on the corresponding address index. Setting `CHAIN_<id>_WATCH_RPC_URL` pins token discovery to that single RPC. Setting only `CHAIN_<id>_WATCH_INDEX_URL` sends both native and token discovery to that index. With both set, the dedicated RPC handles tokens and the index handles native transfers. These settings leave transaction verification on the chain's regular providers.

EVM log and SQD queries estimate a recent window from session creation and cap it at 10,000 blocks. If SQD truncates its response, a single additional filtered request can cover up to the latest 96 blocks. A gap can remain between the two pages. Other chains also use limited address history. A busy wallet, provider outage, rate limit or indexing delay can leave a payment undiscovered. Automatic discovery does not cover internal native transfers through smart contracts.

## Confirmation and storage

Index responses and balance changes cannot authorize credit. The verifier fetches the transaction from the selected network, checks its success, recipient, registered asset, positive raw amount, ownership, canonical evidence and required confirmations. It excludes transfers between wallets of the same merchant. Bitcoin checks all input addresses. SPL verification checks token-account ownership, mint, token program and decimals.

When the verifier sees an included transfer with at least one confirmation before expiry, it can reserve the transaction hash, log index, raw amount and required confirmation count on the payment session. Pending transactions in the mempool do not qualify. The page indicates that confirmation is in progress and disables cancellation and asset changes. This step creates no deposit or credit. Single payments reserve one transfer. Aggregate sessions can reserve up to ten transfers and continue discovery until the original deadline.

For up to 24 hours after that deadline, an open checkout can recheck only those reserved transfers. The verifier fetches each transaction directly, checks its inclusion time against the original payment window and verifies the transfer again. These checks continue in the background when the page closes. Neither deadline is extended. If a transfer disappears or remains unconfirmed beyond the grace period, normal expiry applies. Reconcile any missing funds by hash.

The deposit service rechecks the payment and its selection under lock. The inbox, verified `chain_facts` receipt, transaction, deposit, ledger entries, matching payment outcome and applicable outbox events commit together. Settlement notifications follow the commit. For aggregate payments, each finalized installment reduces the amount due. When the payment URI supports amounts, the QR code uses the remainder while the session is still payable.

The event ID combines `chain_id`, normalized transaction hash and log index or chain equivalent. A receipt includes the observed address, direction, block or slot, block hash, token or mint, symbol, decimals, raw amount, event type and finality metadata. Reprocessing must be a no-op by event ID or return a conflict. It must never duplicate a credit or webhook event.

## Recovery by transaction hash

For a missing payment, first check the network, destination, asset, hash, confirmations and payment status. For a known transaction use the portal rescan action or signed `POST /api/v1/transaction/rescan` with the `transaction:rescan` scope, network and transaction hash. This operation can run with no open checkout and can record canonical block evidence. It does not restart a background scanner or bypass ownership, finality or payment rules. Internal transfers require appropriate provider support, such as EVM transaction traces. When traces are unavailable, a direct transfer to a gateway wallet is still recorded and an internal one is reported as unverifiable. Verify the resulting payment and ledger state before fulfillment.
