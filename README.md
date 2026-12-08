# LaserStream

High-performance gRPC client for streaming real-time Solana data. Built for developers who need reliable, low-latency Solana data with automatic reconnection and historical replay capabilities.

## 🚀 Key Features

- **Auto Reconnection**: Robust reconnection with configurable retry limits  
- **Slot Tracking**: Resumes from the last processed slot on reconnect, and ends the stream with an error if that slot is no longer available instead of skipping ahead
- **Historical Replay**: Backfill missed data from up to about 48 hours back; the oldest available slot varies by endpoint, so check it with `subscribeReplayInfo` (see the [historical replay docs](https://www.helius.dev/docs/laserstream/historical-replay))
- **Channel Options**: Fine-tune gRPC performance, compression, timeouts, buffer sizes
- **Stream Write**: Dynamic subscription updates without reconnecting
- **Replay Control**: Enable/disable slot replay behavior for different use cases
- **Compression**: Gzip and Zstd support (70-80% bandwidth reduction with Zstd)

## 📦 Official SDKs

### TypeScript/JavaScript SDK
- **Location**: [`/javascript`](/javascript)  
- **Install**: `npm install helius-laserstream`
- **Architecture**: Rust core with NAPI bindings for zero-copy performance
- **Performance**: 40x faster than Yellowstone JavaScript client (1.3GB/s vs 30MB/s)
- **Runtime Support**: Node.js 16+ and Bun

### Rust SDK  
- **Location**: [`/rust`](/rust)
- **Install**: `cargo add helius-laserstream`
- **Architecture**: Native Rust implementation with zero overhead

### Go SDK
- **Location**: [`/go`](/go)  
- **Install**: `go get github.com/helius-labs/laserstream-sdk/go/v2`
- **Architecture**: Native Go implementation with goroutine safety

## 🔧 Core Concepts

### Subscription Types
All SDKs support streaming these Solana data types:
- **Accounts**: Account state changes and updates
- **Transactions**: Transaction data with filtering options  
- **Blocks**: Complete block data with transactions and accounts
- **Slots**: Slot progression and metadata
- **Block Metadata**: Block headers without full transaction data
- **Transaction Status**: Transaction confirmation status
- **Entries**: Raw ledger entries
- **Account Data Slices**: Partial account data for efficiency

### Channel Options
Fine-tune gRPC performance with:
- **Connection Settings**: Timeouts, message size limits
- **Keepalive Settings**: Connection stability configuration  
- **Flow Control**: Window sizes, buffer settings
- **Compression**: Gzip or Zstd compression algorithms
- **Performance Options**: TCP settings, HTTP/2 optimization

### Replay Behavior
Control data consistency vs. performance:

**Replay Enabled (Default)**:
- Tracks processed slots internally
- On reconnect, resumes from the last tracked slot, as long as that slot is still in the endpoint's replay window
- If the server rejects a `from_slot` with `OUT_OF_RANGE` (your own, or the resume slot after an outage longer than the replay window), the SDK ends the stream and reports the error instead of resuming at the current slot: the error callback in TypeScript and Go, an `Err` item in Rust
- Slightly higher memory usage for slot tracking

**Replay Disabled**:
- No internal slot tracking
- On reconnect, starts from current slot  
- Faster reconnection, potential data gaps
- Lower memory footprint

### Unary RPCs
All SDKs also expose the Geyser request/response RPCs: `getSlot`, `getBlockHeight`, `getLatestBlockhash`, `isBlockhashValid`, `getVersion`, `ping` and `subscribeReplayInfo`. Rust and TypeScript provide them on a `LaserstreamClient`; in Go they are methods on `Client`. See each SDK's README.

Use `subscribeReplayInfo` to find the oldest slot an endpoint can replay from before subscribing with `from_slot`. A `from_slot` below it fails with `OUT_OF_RANGE`, which ends the stream with an error. When it is below, report the missing slots and backfill them or accept the gap before you resume from the oldest available slot; each SDK's README shows how.

### Stream Write
Dynamically update subscriptions without reconnecting:
- Add new filters to existing streams
- Remove or modify subscription parameters
- Immediate filter changes without connection overhead
- Supported across all three SDKs

## 🛠️ Quick Start Examples

### TypeScript/JavaScript
```typescript
import { subscribe, CommitmentLevel } from 'helius-laserstream';

const stream = await subscribe(
  { apiKey: 'your-key', endpoint: 'your-endpoint' },
  { slots: { client: {} }, commitment: CommitmentLevel.CONFIRMED },
  (update) => console.log('Update:', update),
  (error) => console.error('Error:', error)
);
```

### Rust
```rust
use helius_laserstream::{subscribe, LaserstreamConfig, grpc::SubscribeRequest};

let config = LaserstreamConfig::new(endpoint, api_key);
let request = SubscribeRequest { slots: [("client".to_string(), Default::default())].into(), ..Default::default() };
let (stream, _handle) = subscribe(config, request);
```

### Go
```go
import laserstream "github.com/helius-labs/laserstream-sdk/go/v2"

client := laserstream.NewClient(laserstream.LaserstreamConfig{
    Endpoint: endpoint, APIKey: apiKey,
})
req := &laserstream.SubscribeRequest{
    Slots: map[string]*laserstream.SubscribeRequestFilterSlots{"client": {}},
}
client.Subscribe(req, dataHandler, errorHandler)
```

## 📚 Documentation & Guides

### Official Documentation
- **[LaserStream Overview](https://www.helius.dev/docs/laserstream)** - Complete LaserStream documentation
- **[LaserStream Clients](https://www.helius.dev/docs/laserstream/clients)** - Client SDKs

### LaserStream Guides
- **[Decoding Transaction Data](https://www.helius.dev/docs/laserstream/guides/decoding-transaction-data)** - Learn how to decode and parse transaction data for better understanding
- **[Account Subscription](https://www.helius.dev/docs/laserstream/guides/account-subscription)** - Subscribe to account updates and efficiently track on-chain state changes
- **[Measuring Latency](https://www.helius.dev/docs/laserstream/guides/measuring-latency)** - Measure and optimize LaserStream latency for your application

### Getting Started
Each SDK directory contains:
- **Installation instructions** and dependencies
- **Comprehensive examples** for all subscription types  
- **Channel options configuration** examples
- **Stream write usage** patterns
- **Language-specific best practices**

## 📄 License

This project is licensed under the MIT License - see the [LICENSE](LICENSE) file for details.