# Laserstream TypeScript Client

High-performance TypeScript client for streaming real-time Solana data via Laserstream with automatic reconnection and slot tracking.

## Installation

```bash
npm install helius-laserstream
```

## Quick Start

```typescript
import { subscribe, CommitmentLevel, LaserstreamConfig } from 'helius-laserstream';

async function main() {
  const config: LaserstreamConfig = {
    apiKey: 'your-api-key',
    endpoint: 'https://laserstream-mainnet-tyo.helius-rpc.com',
  };

  const request = {
    slots: {
      client: {}
    },
    commitment: CommitmentLevel.CONFIRMED,
  };

  const stream = await subscribe(
    config,
    request,
    async (update) => {
      console.log('Received:', update);
    },
    async (error) => {
      console.error('Error:', error);
    }
  );
}

main().catch(console.error);
```

## Configuration Examples

### Basic Configuration
```typescript
const config: LaserstreamConfig = {
  apiKey: 'your-api-key',
  endpoint: 'https://laserstream-mainnet-tyo.helius-rpc.com',

};
```

### Advanced Configuration with Channel Options
```typescript
import { LaserstreamConfig, ChannelOptions, CompressionAlgorithms } from 'helius-laserstream';

const channelOptions: ChannelOptions = {
  // Connection settings
  connectTimeoutSecs: 20,
  maxDecodingMessageSize: 2_000_000_000,  // 2GB
  maxEncodingMessageSize: 64_000_000,     // 64MB
  
  // Keepalive settings
  http2KeepAliveIntervalSecs: 15,
  keepAliveTimeoutSecs: 10,
  keepAliveWhileIdle: true,
  
  // Flow control
  initialStreamWindowSize: 8_388_608,      // 8MB
  initialConnectionWindowSize: 16_777_216, // 16MB
  
  // Performance
  http2AdaptiveWindow: true,
  tcpNodelay: true,
  bufferSize: 131_072, // 128KB
};

const config: LaserstreamConfig = {
  apiKey: 'your-api-key',
  endpoint: 'your-endpoint',
  maxReconnectAttempts: 10,
  channelOptions: channelOptions,
};
```

### Replay Control
```typescript
// Disable replay - start from current slot on reconnect
const config: LaserstreamConfig = {
  apiKey: 'your-api-key',
  endpoint: 'your-endpoint',
  replay: false, // Potential data gaps
};

// Enable replay (default) - resume from the last tracked slot
config.replay = true; // While that slot is in the replay window
```

With replay enabled, a reconnect resumes from the last tracked slot. If the server rejects a `fromSlot` with `OUT_OF_RANGE`, either yours or the resume slot after an outage longer than the replay window, the stream ends and `onError` receives the error, whose message includes the server's (`Requested slot X is older than the oldest available slot Y. ...`). The SDK does not drop `fromSlot` and resume at the current slot. See [Picking a valid `fromSlot`](#picking-a-valid-fromslot) for handling the gap.

### Intra-Slot Updates
By default, confirmed and finalized subscriptions receive the last write of each account per slot. Intra-slot updates deliver every write instead.

> **Note:** Retention for intra-slot updates is limited. A `fromSlot` older than the retention period fails with `OUT_OF_RANGE` (passed to `onError`) instead of retrying.
```typescript
const config: LaserstreamConfig = {
  apiKey: 'your-api-key',
  endpoint: 'your-endpoint',
  intraSlotUpdates: true,
};
```

## Subscription Examples

### Account Subscriptions
```typescript
const request = {
  accounts: {
    "usdc-accounts": {
      account: ["EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"],
      owner: [],
      filters: []
    },
    "token-program-accounts": {
      account: [],
      owner: ["TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"],
      filters: []
    }
  },
  commitment: CommitmentLevel.CONFIRMED,
};
```

### Transaction Subscriptions
```typescript
const request = {
  transactions: {
    "token-txs": {
      accountInclude: ["TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"],
      accountExclude: [],
      accountRequired: [],
      vote: false,
      failed: false
    },
    "pump-txs": {
      accountInclude: ["pAMMBay6oceH9fJKBRHGP5D4bD4sWpmSwMn52FMfXEA"],
      accountExclude: [],
      accountRequired: [],
      vote: false,
      failed: false
    }
  },
  commitment: CommitmentLevel.CONFIRMED,
};
```

#### tokenAccounts (ATA) Expansion

Set `tokenAccounts` on a transaction filter to also match transactions that
touch an **Associated Token Account (ATA)** owned by one of the `accountInclude`
wallets, not just transactions naming the wallet directly. Modes (server wire
values):

- `"none"` — no expansion (default; same as omitting the field).
- `"balanceChanged"` — also match txs touching an ATA owned by an
  `accountInclude` wallet whose token balance changed.
- `"all"` — match any tx touching an ATA owned by an `accountInclude` wallet.

```typescript
const request = {
  transactions: {
    "wallet-and-atas": {
      accountInclude: ["vines1vzrYbzLMRdu58ou5XTby4qAqVRLmqo36NKPTg"],
      accountExclude: [],
      accountRequired: [],
      vote: false,
      failed: false,
      tokenAccounts: "balanceChanged",
    },
  },
  commitment: CommitmentLevel.CONFIRMED,
};
```

See [`examples/token-accounts-sub.ts`](./examples/token-accounts-sub.ts).

#### matchMints (subscribe by token mint)

Set `matchMints: true` so `accountInclude` / `accountExclude` /
`accountRequired` also match against the **mints of pre/post token balances**.
Put mints in `accountInclude` to stream every transaction touching those
tokens — including classic SPL `Transfer`s, whose account keys never contain
the mint (an account-key filter alone misses them).

```typescript
const request = {
  transactions: {
    "usdc-txs": {
      accountInclude: ["EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"], // USDC mint
      accountExclude: [],
      accountRequired: [],
      vote: false,
      failed: false,
      matchMints: true,
    },
  },
  commitment: CommitmentLevel.CONFIRMED,
};
```

### Block Subscriptions
```typescript
const request = {
  blocks: {
    "all-blocks": {
      includeTransactions: true,
      includeAccounts: true
    }
  },
  blocksMeta: {
    "block-metadata": {}
  },
  commitment: CommitmentLevel.CONFIRMED,
};
```

### Block Footer Certificates
Alpenglow block footers carry the block's finalization and reward certificates when the footer filter sets `includeCertificates`. Omitted or `false` sends footer metadata only, with `blockFinalCert`, `skipRewardCert` and `notarRewardCert` set to `null`.

If a request has several footer filters and only some set `includeCertificates`, each footer arrives as **two** updates: first one without certificates, whose `filters` lists the filters that did not opt in, then one with certificates, listing the filters that did. This matches Triton and is not a duplicate.
```typescript
const request = {
  blockFooter: {
    "footers": { includeCertificates: true }
  },
};

// In the data callback:
const cert = update.blockFooter?.blockFinalCert;
if (cert) {
  // cert.finalAggregate / cert.notarAggregate: { signatureKind, signature (96-byte compressed BLS), blockId, signerBitmap }
}
```

### Slot Subscriptions
```typescript
const request = {
  slots: {
    "confirmed-slots": {
      filterByCommitment: true
    },
    "all-slots": {
      filterByCommitment: false
    }
  },
  commitment: CommitmentLevel.CONFIRMED,
};
```

### Multiple Subscriptions
```typescript
const request = {
  accounts: {
    "usdc-accounts": {
      account: ["EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"],
      owner: [],
      filters: []
    }
  },
  transactions: {
    "token-txs": {
      accountInclude: ["TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"],
      accountExclude: [],
      accountRequired: [],
      vote: false,
      failed: false
    }
  },
  slots: {
    "slots": {}
  },
  commitment: CommitmentLevel.CONFIRMED,
};
```

## Unary RPCs

Besides streaming, the Geyser service exposes request/response RPCs. Create a `LaserstreamClient` once and reuse it: all calls share one connection, which opens on the first call.

```typescript
import { LaserstreamClient, CommitmentLevel } from 'helius-laserstream';

const client = new LaserstreamClient({ apiKey: 'your-api-key', endpoint: 'your-endpoint' });

const { slot } = await client.getSlot(CommitmentLevel.CONFIRMED);
const { blockHeight } = await client.getBlockHeight();
const bh = await client.getLatestBlockhash(); // { blockhash, slot, lastValidBlockHeight }
const { valid } = await client.isBlockhashValid(bh.blockhash);
const { version } = await client.getVersion();
const { count } = await client.ping(1);
const { firstAvailable } = await client.subscribeReplayInfo();

client.close(); // release the connection when done
```

If you omit `commitment`, the server default is used. uint64 values (slots, heights) are returned as decimal strings, the same as in `subscribe` updates.

Each call has a deadline of `timeoutMs` (default `30000`), which includes connecting if the connection isn't open yet, e.g. `new LaserstreamClient({ apiKey, endpoint, timeoutMs: 5000 })`. `close()` releases the connection; calls already in flight complete, and a later call opens a new connection.

### Picking a valid `fromSlot`

`subscribeReplayInfo()` returns the oldest slot the endpoint can replay from. Call it on the endpoint you subscribe to, right before subscribing: the value moves forward as old data is evicted. A `fromSlot` below it fails with `OUT_OF_RANGE` (passed to `onError`) instead of streaming.

```typescript
import { LaserstreamClient } from 'helius-laserstream';

type ReplayCheck =
  | { status: 'covered' } // keep fromSlot
  | { status: 'gap'; missing: [number, number]; floor: number }
  | { status: 'unknown' }; // the endpoint reported no replay data

async function checkReplay(client: LaserstreamClient, fromSlot: number): Promise<ReplayCheck> {
  const { firstAvailable } = await client.subscribeReplayInfo();
  if (firstAvailable === undefined) return { status: 'unknown' };
  // firstAvailable is a decimal string, but fromSlot must be a number.
  const floor = Number(firstAvailable);
  if (fromSlot >= floor) return { status: 'covered' };
  return { status: 'gap', missing: [fromSlot, floor - 1], floor };
}
```

- `covered`: subscribe with your `fromSlot`.
- `gap`: slots `missing[0]` through `missing[1]` can't be replayed from this endpoint. Report that range, then backfill it from another source or record that you accept the gap, before you subscribe with `fromSlot: floor`. Don't move a stored checkpoint past the gap without recording it.
- `unknown`: replay coverage is unknown. Report it, and decide whether to retry later or subscribe without `fromSlot`, which also leaves a gap.

This only reports the lower bound; it can't detect gaps in storage above it.

## Stream Write - Dynamic Updates

```typescript
// Initial subscription
const stream = await subscribe(config, initialRequest, onData, onError);

// Later, update subscription dynamically
stream.write({
  accounts: {
    "new-program": {
      owner: ["new-program-id"],
      account: [],
      filters: []
    }
  }
});
```

## Compressed Account Filters (Cuckoo)

When you track a large set of accounts (tens of thousands to millions), sending an
explicit pubkey list in every `SubscribeRequest` is expensive (~32 bytes/account).
A **cuckoo filter** replaces that list with a compact probabilistic set
(~3 bytes/account). The server matches accounts against the filter with **no false
negatives** and **<1% false positives** — you re-check each incoming account locally
against your exact set with `contains()`, making the stream exact for your code.

```typescript
import { subscribe, CommitmentLevel, CompressedAccountFilterSet } from 'helius-laserstream';

// Size the filter for your peak tracked-set size.
const tracked = new CompressedAccountFilterSet(2_000_000);
for (const pubkey of myTrackedPubkeys) {
  tracked.insert(pubkey); // base58 string, Uint8Array/Buffer, or web3.js PublicKey
}

// Attach the filter to the request (no explicit account list needed).
const request = { accounts: {}, commitment: CommitmentLevel.CONFIRMED };
tracked.insertIntoSubscribeRequest(request, 'tracked_accounts');

const stream = await subscribe(config, request, (update) => {
  const acct = update.account?.account;
  // Re-check locally to drop the server's rare false positives.
  if (acct && tracked.contains(acct.pubkey)) {
    handleTrackedAccount(acct);
  }
});
```

Update the tracked set on the fly and re-send on the **same** stream:

```typescript
tracked.insert(newPubkey);   // or tracked.remove(oldPubkey)
if (tracked.takeDirty()) {   // only re-send when the set actually changed
  tracked.insertIntoSubscribeRequest(request, 'tracked_accounts');
  await stream.write(request);
}
```

The same filter also works on **transaction** subscriptions, where it stands in for the
`accountInclude` list (match any transaction that mentions a tracked account):

```typescript
const tracked = new CompressedAccountFilterSet(2_000_000);
for (const pubkey of myTrackedPubkeys) {
  tracked.insert(pubkey);
}

const request = { transactions: {}, commitment: CommitmentLevel.CONFIRMED };
request.transactions['tracked_transactions'] = tracked.toTransactionFilter();

const stream = await subscribe(config, request, (update) => {
  // Re-check the touched accounts locally to drop the server's rare false positives.
  console.log('transaction update:', update.transaction);
});
```

Notes:
- **Account and transaction subscriptions.** Filters up to 32 MiB (~10M accounts).
- `insert()` throws `TableFullError` if the filter saturates — rebuild with a larger capacity.
- `contains()` is exact (backed by an internal `Set`); the cuckoo table is used only on the wire.

## Compression Examples

### Zstd Compression
```typescript
import { CompressionAlgorithms } from 'helius-laserstream';

const config: LaserstreamConfig = {
  apiKey: 'your-api-key',
  endpoint: 'your-endpoint',
  channelOptions: {
    'grpc.default_compression_algorithm': CompressionAlgorithms.zstd,
    'grpc.max_receive_message_length': 1_000_000_000,
  }
};
```

### Gzip Compression
```typescript
const config: LaserstreamConfig = {
  apiKey: 'your-api-key',
  endpoint: 'your-endpoint',
  channelOptions: {
    'grpc.default_compression_algorithm': CompressionAlgorithms.gzip,
    'grpc.max_receive_message_length': 1_000_000_000,
  }
};
```

## Error Handling

```typescript
const stream = await subscribe(
  config,
  request,
  async (update) => {
    // Handle different update types
    if (update.account) {
      console.log('Account update:', update.account.account?.pubkey);
    }
    if (update.transaction) {
      console.log('Transaction:', update.transaction.transaction?.signature);
    }
    if (update.slot) {
      console.log('Slot:', update.slot.slot);
    }
  },
  async (error) => {
    console.error('Stream error:', error);
    // Handle reconnection, network issues, etc.
  }
);
```

## Commitment Levels

```typescript
import { CommitmentLevel } from 'helius-laserstream';

const request = {
  // Latest data (may be rolled back)
  commitment: CommitmentLevel.PROCESSED,
  
  // Confirmed by cluster majority
  // commitment: CommitmentLevel.CONFIRMED,
  
  // Finalized, cannot be rolled back
  // commitment: CommitmentLevel.FINALIZED,
  
  // ... filters
};
```

## Stream Management

```typescript
import { getActiveStreamCount, shutdownAllStreams } from 'helius-laserstream';

// Get active stream count
const activeStreams = getActiveStreamCount();
console.log(`Active streams: ${activeStreams}`);

// Cancel specific stream
stream.cancel();

// Shutdown all streams gracefully
await shutdownAllStreams();
```

## Complete Example

```typescript
import { subscribe, CommitmentLevel, LaserstreamConfig, CompressionAlgorithms } from 'helius-laserstream';

async function main() {
  const config: LaserstreamConfig = {
    apiKey: process.env.LASERSTREAM_API_KEY!,
    endpoint: process.env.LASERSTREAM_ENDPOINT!,
    maxReconnectAttempts: 10,
    channelOptions: {
      'grpc.default_compression_algorithm': CompressionAlgorithms.zstd,
      'grpc.max_receive_message_length': 1_000_000_000,
    }
  };

  const request = {
    slots: {
      "client": {}
    },
    transactions: {
      "token-txs": {
        accountInclude: ["TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"],
        accountExclude: [],
        accountRequired: [],
        vote: false,
        failed: false
      }
    },
    commitment: CommitmentLevel.CONFIRMED,
  };

  try {
    const stream = await subscribe(
      config,
      request,
      async (update) => {
        if (update.slot) {
          console.log(`Slot ${update.slot.slot}: parent=${update.slot.parent}`);
        }
        if (update.transaction) {
          console.log(`Transaction: ${update.transaction.transaction?.signature}`);
        }
      },
      async (error) => {
        console.error('Stream error:', error);
      }
    );

    console.log(`Stream connected: ${stream.id}`);
    
    // Handle graceful shutdown
    process.on('SIGINT', () => {
      console.log('Shutting down...');
      stream.cancel();
      process.exit(0);
    });
    
  } catch (error) {
    console.error('Failed to start stream:', error);
    process.exit(1);
  }
}

main().catch(console.error);
```

## Runtime Support

### Node.js
```bash
node your-app.js
# or with TypeScript
npx ts-node your-app.ts
```

### Bun
```bash
bun your-app.js
# or with TypeScript  
bun your-app.ts
```

Both runtimes support Node-API (NAPI) bindings natively.

## Requirements

- Node.js 16.0.0 or later
- Valid Laserstream API key

The [cuckoo account example](./examples/cuckoo-account-sub.ts) and its address
interoperability tests use Solana Kit and require Node.js 20.18 or later.
Kit is a development dependency. Applications can pass a Kit address directly
to the filter and check incoming public keys as raw bytes.

## Examples Directory

See [`./examples/`](./examples/) for complete working examples:

- [`account-sub.ts`](./examples/account-sub.ts) - Account subscriptions
- [`transaction-sub.ts`](./examples/transaction-sub.ts) - Transaction filtering
- [`block-sub.ts`](./examples/block-sub.ts) - Block data streaming  
- [`slot-sub.ts`](./examples/slot-sub.ts) - Slot progression
- [`channel-options-example.ts`](./examples/channel-options-example.ts) - Performance tuning
- [`stream-write-example.ts`](./examples/stream-write-example.ts) - Dynamic updates
- [`compression-example.ts`](./examples/compression-example.ts) - Gzip compression
- [`compression-zstd-example.ts`](./examples/compression-zstd-example.ts) - Zstd compression