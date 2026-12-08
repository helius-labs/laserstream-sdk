# Laserstream Rust Client

High-performance Rust client for streaming real-time Solana data via Laserstream with automatic reconnection and slot tracking.

## Installation

Add to your `Cargo.toml`:

```toml
[dependencies]
helius-laserstream = "0.0.9"
futures-util = "0.3"
tokio = { version = "1", features = ["rt-multi-thread", "macros"] }
```

Or use `cargo add`:

```bash
cargo add helius-laserstream futures-util
cargo add tokio --features rt-multi-thread,macros
```

## Quick Start

```rust
use futures_util::StreamExt;
use helius_laserstream::{subscribe, LaserstreamConfig, grpc::SubscribeRequest};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let config = LaserstreamConfig::new(
        "https://laserstream-mainnet-tyo.helius-rpc.com".to_string(),
        "your-api-key".to_string()
    );

    let request = SubscribeRequest {
        slots: [("client".to_string(), Default::default())].into(),
        ..Default::default()
    };

    let (stream, _handle) = subscribe(config, request);
    futures::pin_mut!(stream);

    while let Some(result) = stream.next().await {
        match result {
            Ok(update) => println!("Received: {:?}", update),
            Err(e) => eprintln!("Error: {}", e),
        }
    }

    Ok(())
}
```

## Configuration Examples

### Basic Configuration
```rust
use helius_laserstream::LaserstreamConfig;

let config = LaserstreamConfig::new(
    "https://laserstream-mainnet-tyo.helius-rpc.com".to_string(),
    "your-api-key".to_string()
);
```

### Advanced Configuration
```rust
use helius_laserstream::{LaserstreamConfig, ChannelOptions};

let channel_options = ChannelOptions::default()
    .with_connect_timeout_secs(20)
    .with_max_receive_message_length(2_000_000_000) // 2GB
    .with_max_send_message_length(64_000_000)       // 64MB
    .with_keepalive_time_secs(15)
    .with_keepalive_timeout_secs(10)
    .with_initial_stream_window_size(8_388_608)     // 8MB
    .with_initial_connection_window_size(16_777_216) // 16MB
    .with_zstd_compression();

let config = LaserstreamConfig::new(endpoint, api_key)
    .with_max_reconnect_attempts(10)
    .with_channel_options(channel_options);
```

### Replay Control
```rust
// Disable replay - start from current slot on reconnect
let config = LaserstreamConfig::new(endpoint, api_key)
    .with_replay(false); // Potential data gaps

// Enable replay (default) - resume from the last tracked slot
let config = LaserstreamConfig::new(endpoint, api_key)
    .with_replay(true); // While that slot is in the replay window
```

With replay enabled, a reconnect resumes from the last tracked slot. If the server rejects a `from_slot` with `OUT_OF_RANGE`, either yours or the resume slot after an outage longer than the replay window, the stream yields `Err(LaserstreamError::Status(status))` with the server's code and message (`Requested slot X is older than the oldest available slot Y. ...`) and then ends. The SDK does not drop `from_slot` and resume at the current slot. See [Picking a valid `from_slot`](#picking-a-valid-from_slot) for handling the gap.

### Intra-Slot Updates
By default, confirmed and finalized subscriptions receive the last write of each account per slot. Intra-slot updates deliver every write instead. Enable them with `subscribe_with_options`.

> **Note:** Retention for intra-slot updates is limited. A `from_slot` older than the retention period fails with `OUT_OF_RANGE` instead of retrying.
```rust
use helius_laserstream::{subscribe_with_options, SubscribeOptions};

let options = SubscribeOptions::default().with_intra_slot_updates(true);
let (stream, handle) = subscribe_with_options(config, request, options);
```

## Subscription Examples

### Account Subscriptions
```rust
use helius_laserstream::grpc::{SubscribeRequest, SubscribeRequestFilterAccounts};
use std::collections::HashMap;

let request = SubscribeRequest {
    accounts: HashMap::from([
        (
            "usdc-accounts".to_string(),
            SubscribeRequestFilterAccounts {
                account: vec!["EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v".to_string()],
                ..Default::default()
            }
        ),
        (
            "token-program-accounts".to_string(),
            SubscribeRequestFilterAccounts {
                owner: vec!["TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA".to_string()],
                ..Default::default()
            }
        )
    ]),
    ..Default::default()
};
```

### Transaction Subscriptions
```rust
use helius_laserstream::grpc::{SubscribeRequest, SubscribeRequestFilterTransactions};

let request = SubscribeRequest {
    transactions: HashMap::from([
        (
            "token-txs".to_string(), 
            SubscribeRequestFilterTransactions {
                account_include: vec!["TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA".to_string()],
                vote: Some(false),
                failed: Some(false),
                ..Default::default()
            }
        ),
        (
            "pump-txs".to_string(),
            SubscribeRequestFilterTransactions {
                account_include: vec!["pAMMBay6oceH9fJKBRHGP5D4bD4sWpmSwMn52FMfXEA".to_string()],
                vote: Some(false),
                failed: Some(false),
                ..Default::default()
            }
        )
    ]),
    ..Default::default()
};
```

#### tokenAccounts (ATA) Expansion

Set `token_accounts` on a transaction filter to also match transactions that
touch an **Associated Token Account (ATA)** owned by one of the
`account_include` wallets, not just transactions naming the wallet directly.
Modes:

- unset (`None`) — no expansion (default).
- `TokenAccountExpansionControlFlag::BalanceChanged` — also match txs touching
  an ATA owned by an `account_include` wallet whose token balance changed.
- `TokenAccountExpansionControlFlag::All` — match any tx touching an ATA owned
  by an `account_include` wallet.

```rust
use helius_laserstream::grpc::{
    SubscribeRequest, SubscribeRequestFilterTransactions, TokenAccountExpansionControlFlag,
};

let request = SubscribeRequest {
    transactions: HashMap::from([(
        "wallet-and-atas".to_string(),
        SubscribeRequestFilterTransactions {
            account_include: vec!["vines1vzrYbzLMRdu58ou5XTby4qAqVRLmqo36NKPTg".to_string()],
            vote: Some(false),
            failed: Some(false),
            token_accounts: Some(TokenAccountExpansionControlFlag::BalanceChanged as i32),
            ..Default::default()
        },
    )]),
    ..Default::default()
};
```

See [`examples/token_accounts_filter.rs`](./examples/token_accounts_filter.rs).

#### match_mints (subscribe by token mint)

Set `match_mints: true` so `account_include` / `account_exclude` /
`account_required` also match against the **mints of pre/post token balances**.
Put mints in `account_include` to stream every transaction touching those
tokens — including classic SPL `Transfer`s, whose account keys never contain
the mint (an account-key filter alone misses them).

```rust
use helius_laserstream::grpc::{SubscribeRequest, SubscribeRequestFilterTransactions};

let request = SubscribeRequest {
    transactions: HashMap::from([(
        "usdc-txs".to_string(),
        SubscribeRequestFilterTransactions {
            // USDC mint
            account_include: vec!["EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v".to_string()],
            vote: Some(false),
            failed: Some(false),
            match_mints: true,
            ..Default::default()
        },
    )]),
    ..Default::default()
};
```

### Block Subscriptions
```rust
use helius_laserstream::grpc::{
    SubscribeRequest, SubscribeRequestFilterBlocks, SubscribeRequestFilterBlocksMeta
};

let request = SubscribeRequest {
    blocks: HashMap::from([
        (
            "all-blocks".to_string(),
            SubscribeRequestFilterBlocks {
                include_transactions: Some(true),
                include_accounts: Some(true),
                ..Default::default()
            }
        )
    ]),
    blocks_meta: HashMap::from([
        (
            "block-metadata".to_string(),
            SubscribeRequestFilterBlocksMeta::default()
        )
    ]),
    ..Default::default()
};
```

### Block Footer Certificates
Alpenglow block footers carry the block's finalization and reward certificates when the footer filter sets `include_certificates`. Omitted or `false` sends footer metadata only, with `block_final_cert`, `skip_reward_cert` and `notar_reward_cert` set to `None`.

If a request has several footer filters and only some set `include_certificates`, each footer arrives as **two** updates: first one without certificates, whose `filters` lists the filters that did not opt in, then one with certificates, listing the filters that did. This matches Triton and is not a duplicate.
```rust
use helius_laserstream::grpc::{
    subscribe_update::UpdateOneof, SubscribeRequest, SubscribeRequestFilterBlockFooter,
};

let request = SubscribeRequest {
    block_footer: HashMap::from([(
        "footers".to_string(),
        SubscribeRequestFilterBlockFooter { include_certificates: Some(true) },
    )]),
    ..Default::default()
};

// In the stream loop:
if let Some(UpdateOneof::BlockFooter(footer)) = update.update_oneof {
    if let Some(cert) = footer.block_final_cert {
        // cert.final_aggregate / cert.notar_aggregate: BlockFooterVotesAggregate
        // { signature_kind, signature (96-byte compressed BLS), block_id, signer_bitmap }
    }
}
```

### Slot Subscriptions
```rust
use helius_laserstream::grpc::{SubscribeRequest, SubscribeRequestFilterSlots};

let request = SubscribeRequest {
    slots: HashMap::from([
        (
            "confirmed-slots".to_string(),
            SubscribeRequestFilterSlots {
                filter_by_commitment: Some(true),
                ..Default::default()
            }
        ),
        (
            "all-slots".to_string(),
            SubscribeRequestFilterSlots::default()
        )
    ]),
    ..Default::default()
};
```

### Multiple Subscriptions
```rust
use helius_laserstream::grpc::*;
use std::collections::HashMap;

let mut request = SubscribeRequest::default();

// Add accounts filter
request.accounts.insert(
    "usdc-accounts".to_string(),
    SubscribeRequestFilterAccounts {
        account: vec!["EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v".to_string()],
        ..Default::default()
    }
);

// Add transactions filter  
request.transactions.insert(
    "token-txs".to_string(),
    SubscribeRequestFilterTransactions {
        account_include: vec!["TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA".to_string()],
        vote: Some(false),
        ..Default::default()
    }
);

// Add slots filter
request.slots.insert(
    "slots".to_string(),
    SubscribeRequestFilterSlots::default()
);
```

## Unary RPCs

Besides streaming, the Geyser service exposes request/response RPCs. Use `LaserstreamClient`: connect once and reuse it (it's cheap to clone, and clones share one HTTP/2 connection).

```rust
use helius_laserstream::{LaserstreamClient, LaserstreamConfig, grpc::CommitmentLevel};

let client = LaserstreamClient::connect(LaserstreamConfig::new(endpoint, api_key)).await?;

let slot = client.get_slot(Some(CommitmentLevel::Confirmed)).await?.slot;
let height = client.get_block_height(None).await?.block_height;
let bh = client.get_latest_blockhash(None).await?; // .blockhash, .slot, .last_valid_block_height
let valid = client.is_blockhash_valid(&bh.blockhash, None).await?.valid;
let version = client.get_version().await?.version;
let pong = client.ping(1).await?.count;
let first_available = client.subscribe_replay_info().await?.first_available; // Option<u64>
```

`commitment: None` uses the server default. Every method returns the proto response type from `helius_laserstream::grpc`.

### Picking a valid `from_slot`

`subscribe_replay_info` returns the oldest slot the endpoint can replay from. Call it on the endpoint you subscribe to, right before subscribing: the value moves forward as old data is evicted. A `from_slot` below it fails with `OUT_OF_RANGE` (an `Err` item on the stream) instead of streaming.

```rust
use helius_laserstream::{LaserstreamClient, LaserstreamError};

/// How much of `from_slot` onward the endpoint can replay.
enum ReplayCheck {
    /// Subscribe with `from_slot`.
    Covered,
    /// Slots in `missing` can't be replayed from this endpoint; replay starts at `floor`.
    Gap { missing: std::ops::RangeInclusive<u64>, floor: u64 },
    /// The endpoint reported no replay data, so coverage is unknown.
    Unknown,
}

async fn check_replay(client: &LaserstreamClient, from_slot: u64) -> Result<ReplayCheck, LaserstreamError> {
    Ok(match client.subscribe_replay_info().await?.first_available {
        None => ReplayCheck::Unknown,
        Some(floor) if from_slot >= floor => ReplayCheck::Covered,
        Some(floor) => ReplayCheck::Gap { missing: from_slot..=floor - 1, floor },
    })
}
```

- `Covered`: subscribe with your `from_slot`.
- `Gap`: report `missing`, then backfill it from another source or record that you accept the gap, before you subscribe with `from_slot: Some(floor)`. Don't move a stored checkpoint past the gap without recording it.
- `Unknown`: replay coverage is unknown. Report it, and decide whether to retry later or subscribe without `from_slot`, which also leaves a gap.

This only reports the lower bound; it can't detect gaps in storage above it.

## Stream Write - Dynamic Updates

```rust
use helius_laserstream::grpc::*;
use futures_util::StreamExt;
use tokio::time::{sleep, Duration};

let (stream, handle) = subscribe(config, initial_request);
tokio::pin!(stream);

// In another task or after some condition
let write_handle = handle.clone();
tokio::spawn(async move {
    sleep(Duration::from_secs(5)).await;
    
    let new_request = SubscribeRequest {
        accounts: HashMap::from([
            (
                "new-program".to_string(),
                SubscribeRequestFilterAccounts {
                    owner: vec!["new-program-id".to_string()],
                    ..Default::default()
                }
            )
        ]),
        ..Default::default()
    };
    
    if let Err(e) = write_handle.write(new_request).await {
        eprintln!("Write error: {}", e);
    }
});

// Continue processing stream
while let Some(result) = stream.next().await {
    // Handle updates...
}
```

## Compressed Account Filters (Cuckoo)

When tracking a large set of accounts (tens of thousands to millions), sending an
explicit pubkey list in every `SubscribeRequest` is expensive (~32 bytes/account).
A **cuckoo filter** replaces that list with a compact probabilistic set
(~3 bytes/account): the server matches with **no false negatives** and **<1% false
positives**, and you re-check incoming accounts locally with `contains()`.

`CompressedAccountFilterSet` keeps an exact set alongside the wire filter, so
`remove` and `contains` are exact. Requires `solana-pubkey = "3"`.

```rust
use helius_laserstream::{
    cuckoo::{CompressedAccountFilterSet, Pubkey},
    grpc::SubscribeRequest,
    subscribe, LaserstreamConfig,
};

let mut tracked = CompressedAccountFilterSet::with_capacity(2_000_000)?;
for pk in my_tracked_pubkeys {
    tracked.insert(pk)?; // Err(TableFullError) if under-sized
}

let mut request = SubscribeRequest::default();
tracked.insert_into_subscribe_request(&mut request, "tracked_accounts");

let (stream, handle) = subscribe(config, request);
// ... on each account update, re-check locally:
//     if tracked.contains(pubkey) { /* really tracked */ }

// Update on the fly and re-send on the SAME stream:
tracked.insert(new_pk)?;          // or tracked.remove(old_pk)
if tracked.take_dirty() {
    tracked.insert_into_subscribe_request(&mut request, "tracked_accounts");
    handle.write(request).await?;
}
```

The same filter also works on **transaction subscriptions**: set its `to_proto()`
on a `SubscribeRequestFilterTransactions.cuckoo_account_include` (OR-combined with
the explicit `account_include` list) and add it to `request.transactions`. See
`examples/cuckoo_transaction_filter.rs`.

Filters up to 32 MiB (~10M accounts). See `examples/cuckoo_account_filter.rs`.

## Compression Examples

### Zstd Compression
```rust
let channel_options = ChannelOptions::default()
    .with_zstd_compression();

let config = LaserstreamConfig::new(endpoint, api_key)
    .with_channel_options(channel_options);
```

### Gzip Compression
```rust
let channel_options = ChannelOptions::default()
    .with_gzip_compression();

let config = LaserstreamConfig::new(endpoint, api_key)
    .with_channel_options(channel_options);
```

### Custom Compression
```rust
use helius_laserstream::CompressionEncoding;

let channel_options = ChannelOptions::default()
    .with_compression(CompressionEncoding::Zstd, CompressionEncoding::Gzip);
```

## Error Handling

```rust
use helius_laserstream::LaserstreamError;

while let Some(result) = stream.next().await {
    match result {
        Ok(update) => {
            // Handle different update types
            if let Some(account_update) = &update.account {
                println!("Account: {}", account_update.account.pubkey);
            }
            if let Some(tx_update) = &update.transaction {
                println!("Transaction: {:?}", tx_update.transaction.signature);
            }
            if let Some(slot_update) = &update.slot {
                println!("Slot: {}", slot_update.slot);
            }
        }
        Err(LaserstreamError::Connection(e)) => {
            eprintln!("Connection error: {}", e);
        }
        Err(LaserstreamError::Grpc(e)) => {
            eprintln!("gRPC error: {}", e);
        }
        Err(e) => {
            eprintln!("Other error: {}", e);
        }
    }
}
```

## Commitment Levels

```rust
use helius_laserstream::grpc::CommitmentLevel;

let request = SubscribeRequest {
    // Latest data (may be rolled back)
    commitment: Some(CommitmentLevel::Processed as i32),
    
    // Confirmed by cluster majority
    // commitment: Some(CommitmentLevel::Confirmed as i32),
    
    // Finalized, cannot be rolled back
    // commitment: Some(CommitmentLevel::Finalized as i32),
    
    // ... filters
    ..Default::default()
};
```

## Complete Example with Environment Variables

```rust
use futures_util::StreamExt;
use helius_laserstream::{subscribe, LaserstreamConfig, ChannelOptions, grpc::*};
use std::{env, collections::HashMap};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    // Load environment variables
    dotenv::from_path("../.env").ok();
    
    let api_key = env::var("LASERSTREAM_API_KEY")
        .expect("LASERSTREAM_API_KEY not set");
    let endpoint = env::var("LASERSTREAM_ENDPOINT")
        .expect("LASERSTREAM_ENDPOINT not set");

    // Configure client with compression
    let channel_options = ChannelOptions::default()
        .with_zstd_compression()
        .with_max_receive_message_length(1_000_000_000);

    let config = LaserstreamConfig::new(endpoint, api_key)
        .with_channel_options(channel_options);

    // Create subscription request
    let request = SubscribeRequest {
        slots: HashMap::from([
            ("client".to_string(), SubscribeRequestFilterSlots::default())
        ]),
        transactions: HashMap::from([
            (
                "token-txs".to_string(),
                SubscribeRequestFilterTransactions {
                    account_include: vec!["TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA".to_string()],
                    vote: Some(false),
                    failed: Some(false),
                    ..Default::default()
                }
            )
        ]),
        commitment: Some(CommitmentLevel::Confirmed as i32),
        ..Default::default()
    };

    println!("Connecting to LaserStream...");
    let (stream, _handle) = subscribe(config, request);
    tokio::pin!(stream);

    // Process updates
    while let Some(result) = stream.next().await {
        match result {
            Ok(update) => {
                if let Some(slot) = &update.slot {
                    println!("Slot {}: parent={}", slot.slot, slot.parent);
                }
                if let Some(tx) = &update.transaction {
                    println!("Transaction: {:?}", tx.transaction.signature);
                }
            }
            Err(e) => {
                eprintln!("Stream error: {}", e);
                // The client will automatically attempt to reconnect
            }
        }
    }

    Ok(())
}
```

## Channel Options Builder Pattern

```rust
use helius_laserstream::ChannelOptions;

let options = ChannelOptions::default()
    // Connection settings
    .with_connect_timeout_secs(20)
    .with_timeout_secs(60)
    
    // Message sizes
    .with_max_receive_message_length(2_000_000_000)
    .with_max_send_message_length(64_000_000)
    
    // Keepalive
    .with_keepalive_time_secs(15)
    .with_keepalive_timeout_secs(10)
    .with_keepalive_while_idle(true)
    
    // Flow control
    .with_initial_stream_window_size(8_388_608)
    .with_initial_connection_window_size(16_777_216)
    
    // Performance
    .with_http2_adaptive_window(true)
    .with_tcp_nodelay(true)
    .with_tcp_keepalive_secs(30)
    
    // Compression
    .with_zstd_compression();
```

## Requirements

- Rust 1.70 or later
- Valid Laserstream API key

## Examples Directory

See [`./examples/`](./examples/) for complete working examples:

- [`basic_usage.rs`](./examples/basic_usage.rs) - Getting started
- [`account_sub.rs`](./examples/account_sub.rs) - Account subscriptions
- [`transaction_sub.rs`](./examples/transaction_sub.rs) - Transaction filtering
- [`block_sub.rs`](./examples/block_sub.rs) - Block data streaming
- [`slot_sub.rs`](./examples/slot_sub.rs) - Slot progression
- [`channel-options-example.rs`](./examples/channel-options-example.rs) - Performance tuning
- [`stream_write_example.rs`](./examples/stream_write_example.rs) - Dynamic updates
- [`unary_methods.rs`](./examples/unary_methods.rs) - Unary RPCs (get_slot, get_latest_blockhash, ...)
- [`compression-example.rs`](./examples/compression-example.rs) - Compression usage