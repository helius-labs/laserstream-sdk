# Laserstream Go Client

High-performance Go client for streaming real-time Solana data via Laserstream with automatic reconnection and slot tracking.

## Installation

```bash
go get github.com/helius-labs/laserstream-sdk/go/v2
```

## Quick Start

```go
package main

import (
    "log"
    "os"
    "os/signal"
    "syscall"
    
    laserstream "github.com/helius-labs/laserstream-sdk/go/v2"
)

func main() {
    client := laserstream.NewClient(laserstream.LaserstreamConfig{
        Endpoint: "https://laserstream-mainnet-tyo.helius-rpc.com",
        APIKey:   "your-api-key",
    })

    req := &laserstream.SubscribeRequest{
        Slots: map[string]*laserstream.SubscribeRequestFilterSlots{
            "client": {},
        },
    }

    err := client.Subscribe(req, 
        func(update *laserstream.SubscribeUpdate) {
            log.Printf("Received: %+v", update)
        },
        func(err error) {
            log.Printf("Error: %v", err)
        },
    )
    
    if err != nil {
        log.Fatal(err)
    }

    // Wait for interrupt
    c := make(chan os.Signal, 1)
    signal.Notify(c, syscall.SIGINT, syscall.SIGTERM)
    <-c
    
    client.Close()
}
```

## Configuration Examples

### Basic Configuration
```go
config := laserstream.LaserstreamConfig{
    Endpoint: "https://laserstream-mainnet-tyo.helius-rpc.com",
    APIKey:   "your-api-key",
}
```

### Advanced Configuration with Channel Options
```go
maxAttempts := 10
replay := true
config := laserstream.LaserstreamConfig{
    Endpoint:             endpoint,
    APIKey:               apiKey,
    MaxReconnectAttempts: &maxAttempts,
    Replay:               &replay, // Enable/disable replay
    ChannelOptions: &laserstream.ChannelOptions{
        // Connection settings
        ConnectTimeoutSecs:    20,
        MaxRecvMsgSize:        2 * 1024 * 1024 * 1024, // 2GB
        MaxSendMsgSize:        64 * 1024 * 1024,       // 64MB
        
        // Keepalive settings
        KeepaliveTimeSecs:     15,
        KeepaliveTimeoutSecs:  10,
        PermitWithoutStream:   true,
        
        // Flow control
        InitialWindowSize:     8 * 1024 * 1024,  // 8MB
        InitialConnWindowSize: 16 * 1024 * 1024, // 16MB

        // Buffer sizes
        WriteBufferSize: 128 * 1024,
        ReadBufferSize:  128 * 1024,
    },
}
```

### Replay Control
```go
// Disable replay - start from current slot on reconnect
replay := false
config := laserstream.NewLaserstreamConfig(endpoint, apiKey)
config.Replay = &replay // Potential data gaps

// Enable replay (default) - resume from the last tracked slot
config = laserstream.NewLaserstreamConfig(endpoint, apiKey) // While that slot is in the replay window
```

With replay enabled, a reconnect resumes from the last tracked slot. If the server rejects a `FromSlot` with `OUT_OF_RANGE`, either yours or the resume slot after an outage longer than the replay window, the stream ends and the error callback receives the error: `status.Code(err) == codes.OutOfRange`, and its message includes the server's (`Requested slot X is older than the oldest available slot Y. ...`). The SDK does not drop `FromSlot` and resume at the current slot. See [Picking a valid `FromSlot`](#picking-a-valid-fromslot) for handling the gap.

### Intra-Slot Updates
By default, confirmed and finalized subscriptions receive the last write of each account per slot. Intra-slot updates deliver every write instead.

> **Note:** Retention for intra-slot updates is limited. A `FromSlot` older than the retention period fails with `OUT_OF_RANGE` (reported to the error callback) instead of retrying.
```go
config := laserstream.NewLaserstreamConfig(endpoint, apiKey)
config.IntraSlotUpdates = true
```

## Subscription Examples

### Account Subscriptions
```go
commitmentLevel := laserstream.CommitmentLevel_CONFIRMED
req := &laserstream.SubscribeRequest{
    Accounts: map[string]*laserstream.SubscribeRequestFilterAccounts{
        "usdc-accounts": {
            Account: []string{"EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"},
        },
        "token-program": {
            Owner: []string{"TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"},
        },
    },
    Commitment: &commitmentLevel,
}
```

### Transaction Subscriptions
```go
vote := false
failed := false
req := &laserstream.SubscribeRequest{
    Transactions: map[string]*laserstream.SubscribeRequestFilterTransactions{
        "token-txs": {
            AccountInclude: []string{"TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"},
            Vote:           &vote,
            Failed:         &failed,
        },
        "pump-txs": {
            AccountInclude: []string{"pAMMBay6oceH9fJKBRHGP5D4bD4sWpmSwMn52FMfXEA"},
        },
    },
    Commitment: &commitmentLevel,
}
```

#### tokenAccounts (ATA) Expansion

Set `TokenAccounts` on a transaction filter to also match transactions that
touch an **Associated Token Account (ATA)** owned by one of the
`AccountInclude` wallets, not just transactions naming the wallet directly.
Modes:

- unset (`nil`) — no expansion (default).
- `TokenAccountExpansionControlFlag_BALANCE_CHANGED` — also match txs touching
  an ATA owned by an `AccountInclude` wallet whose token balance changed.
- `TokenAccountExpansionControlFlag_ALL` — match any tx touching an ATA owned
  by an `AccountInclude` wallet.

```go
vote := false
failed := false
req := &laserstream.SubscribeRequest{
    Transactions: map[string]*laserstream.SubscribeRequestFilterTransactions{
        "wallet-and-atas": {
            AccountInclude: []string{"vines1vzrYbzLMRdu58ou5XTby4qAqVRLmqo36NKPTg"},
            Vote:           &vote,
            Failed:         &failed,
            TokenAccounts:  laserstream.TokenAccountExpansionControlFlag_BALANCE_CHANGED.Enum(),
        },
    },
    Commitment: &commitmentLevel,
}
```

See [`examples/token-accounts-sub.go`](./examples/token-accounts-sub.go).

#### MatchMints (subscribe by token mint)

Set `MatchMints: true` so `AccountInclude` / `AccountExclude` /
`AccountRequired` also match against the **mints of pre/post token balances**.
Put mints in `AccountInclude` to stream every transaction touching those
tokens — including classic SPL `Transfer`s, whose account keys never contain
the mint (an account-key filter alone misses them).

```go
vote := false
failed := false
req := &laserstream.SubscribeRequest{
    Transactions: map[string]*laserstream.SubscribeRequestFilterTransactions{
        "usdc-txs": {
            // USDC mint
            AccountInclude: []string{"EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"},
            Vote:           &vote,
            Failed:         &failed,
            MatchMints:     true,
        },
    },
    Commitment: &commitmentLevel,
}
```

### Block Subscriptions
```go
includeTransactions := true
includeAccounts := true
req := &laserstream.SubscribeRequest{
    Blocks: map[string]*laserstream.SubscribeRequestFilterBlocks{
        "all-blocks": {
            IncludeTransactions: &includeTransactions,
            IncludeAccounts:     &includeAccounts,
        },
    },
    Commitment: &commitmentLevel,
}
```

### Block Footer Certificates
Alpenglow block footers carry the block's finalization and reward certificates when the footer filter sets `IncludeCertificates`. Omitted or `false` sends footer metadata only, with `BlockFinalCert`, `SkipRewardCert` and `NotarRewardCert` set to `nil`.

If a request has several footer filters and only some set `IncludeCertificates`, each footer arrives as **two** updates: first one without certificates, whose `Filters` lists the filters that did not opt in, then one with certificates, listing the filters that did. This matches Triton and is not a duplicate.
```go
includeCertificates := true
req := &laserstream.SubscribeRequest{
    BlockFooter: map[string]*laserstream.SubscribeRequestFilterBlockFooter{
        "footers": {IncludeCertificates: &includeCertificates},
    },
}

// In the data callback:
if cert := update.GetBlockFooter().GetBlockFinalCert(); cert != nil {
    // cert.FinalAggregate / cert.NotarAggregate: *laserstream.BlockFooterVotesAggregate
    // {SignatureKind, Signature (96-byte compressed BLS), BlockId, SignerBitmap}
}
```

### Slot Subscriptions
```go
filterByCommitment := true
req := &laserstream.SubscribeRequest{
    Slots: map[string]*laserstream.SubscribeRequestFilterSlots{
        "confirmed-slots": {
            FilterByCommitment: &filterByCommitment,
        },
        "all-slots": {},
    },
    Commitment: &commitmentLevel,
}
```

### Multiple Subscriptions
```go
req := &laserstream.SubscribeRequest{
    Accounts: map[string]*laserstream.SubscribeRequestFilterAccounts{
        "usdc": {
            Account: []string{"EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"},
        },
    },
    Transactions: map[string]*laserstream.SubscribeRequestFilterTransactions{
        "token-txs": {
            AccountInclude: []string{"TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"},
            Vote:           &[]bool{false}[0],
        },
    },
    Slots: map[string]*laserstream.SubscribeRequestFilterSlots{
        "slots": {},
    },
    Commitment: &commitmentLevel,
}
```

## Unary RPCs

Besides streaming, the Geyser service exposes request/response RPCs. They are methods on the same `Client`, so you don't need to call `Subscribe` first. Unary calls share one connection, created on first use and closed by `Close()`.

```go
client := laserstream.NewClient(laserstream.NewLaserstreamConfig(endpoint, apiKey))
defer client.Close()

slot, err := client.GetSlot(ctx, laserstream.CommitmentLevel_CONFIRMED) // slot.Slot
height, err := client.GetBlockHeight(ctx)                               // commitment optional
bh, err := client.GetLatestBlockhash(ctx)                               // bh.Blockhash, bh.Slot, bh.LastValidBlockHeight
valid, err := client.IsBlockhashValid(ctx, bh.Blockhash)                // valid.Valid
version, err := client.GetVersion(ctx)
pong, err := client.Ping(ctx, 1)
replay, err := client.SubscribeReplayInfo(ctx)                          // *replay.FirstAvailable
```

If `ctx` has no deadline, a default of `laserstream.DefaultUnaryTimeout` (30s) is applied.

### Picking a valid `FromSlot`

`SubscribeReplayInfo` returns the oldest slot the endpoint can replay from. Call it on the endpoint you subscribe to, right before subscribing: the value moves forward as old data is evicted. A `FromSlot` below it fails with `OUT_OF_RANGE` (reported to the error callback) instead of streaming.

```go
// ReplayCheck says how much of fromSlot onward the endpoint can replay.
type ReplayCheck struct {
	Known  bool   // false: the endpoint reported no replay data, so coverage is unknown
	Floor  uint64 // oldest replayable slot
	HasGap bool   // true: slots fromSlot..Floor-1 can't be replayed from this endpoint
}

func checkReplay(ctx context.Context, client *laserstream.Client, fromSlot uint64) (ReplayCheck, error) {
	info, err := client.SubscribeReplayInfo(ctx)
	if err != nil {
		return ReplayCheck{}, err
	}
	if info.FirstAvailable == nil {
		return ReplayCheck{}, nil
	}
	floor := *info.FirstAvailable
	return ReplayCheck{Known: true, Floor: floor, HasGap: fromSlot < floor}, nil
}
```

- Known, no gap: subscribe with your `FromSlot`.
- `HasGap`: slots `fromSlot` through `Floor-1` can't be replayed from this endpoint. Report that range, then backfill it from another source or record that you accept the gap, before you subscribe with `FromSlot` set to `Floor`. Don't move a stored checkpoint past the gap without recording it.
- Not `Known`: replay coverage is unknown. Report it, and decide whether to retry later or subscribe without `FromSlot`, which also leaves a gap.

This only reports the lower bound; it can't detect gaps in storage above it.

## Stream Write - Dynamic Updates

```go
// Initial subscription
client.Subscribe(initialRequest, dataHandler, errorHandler)

// Later, update subscription dynamically
newRequest := &laserstream.SubscribeRequest{
    Accounts: map[string]*laserstream.SubscribeRequestFilterAccounts{
        "new-program": {
            Owner: []string{"new-program-id"},
        },
    },
}

err := client.Write(newRequest)
if err != nil {
    log.Printf("Write error: %v", err)
}
```

## Error Handling

```go
err := client.Subscribe(req,
    func(update *laserstream.SubscribeUpdate) {
        // Handle different update types
        if account := update.GetAccount(); account != nil {
            log.Printf("Account update: %s", account.Account.Pubkey)
        }
        if tx := update.GetTransaction(); tx != nil {
            log.Printf("Transaction: %s", tx.Transaction.Signature)
        }
        if slot := update.GetSlot(); slot != nil {
            log.Printf("Slot: %d", slot.Slot)
        }
    },
    func(err error) {
        // Handle errors, reconnection attempts
        log.Printf("Stream error: %v", err)
    },
)
```

## Commitment Levels

```go
// Latest data (may be rolled back)
commitmentLevel := laserstream.CommitmentLevel_PROCESSED

// Confirmed by cluster majority  
commitmentLevel := laserstream.CommitmentLevel_CONFIRMED

// Finalized, cannot be rolled back
commitmentLevel := laserstream.CommitmentLevel_FINALIZED

req := &laserstream.SubscribeRequest{
    Commitment: &commitmentLevel,
    // ... filters
}
```

## Complete Example with Signal Handling

```go
package main

import (
    "log"
    "os"
    "os/signal"
    "syscall"

    laserstream "github.com/helius-labs/laserstream-sdk/go/v2"
    "github.com/joho/godotenv"
)

func main() {
    // Load environment variables
    godotenv.Load()
    
    endpoint := os.Getenv("LASERSTREAM_ENDPOINT")
    apiKey := os.Getenv("LASERSTREAM_API_KEY")
    
    if endpoint == "" || apiKey == "" {
        log.Fatal("LASERSTREAM_ENDPOINT and LASERSTREAM_API_KEY required")
    }

    // Configure client
    config := laserstream.LaserstreamConfig{
        Endpoint: endpoint,
        APIKey:   apiKey,
    }
    
    client := laserstream.NewClient(config)
    defer client.Close()

    // Create subscription
    commitmentLevel := laserstream.CommitmentLevel_CONFIRMED
    req := &laserstream.SubscribeRequest{
        Slots: map[string]*laserstream.SubscribeRequestFilterSlots{
            "client": {},
        },
        Commitment: &commitmentLevel,
    }

    // Subscribe with handlers
    err := client.Subscribe(req,
        func(update *laserstream.SubscribeUpdate) {
            if slot := update.GetSlot(); slot != nil {
                log.Printf("Slot %d: parent=%d", 
                    slot.Slot, 
                    slot.GetParent())
            }
        },
        func(err error) {
            log.Printf("Error: %v", err)
        },
    )
    
    if err != nil {
        log.Fatal(err)
    }

    // Wait for interrupt signal
    sigChan := make(chan os.Signal, 1)
    signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
    <-sigChan
    
    log.Println("Shutting down...")
}
```

## Go-Specific Features

- **Context Support**: All operations respect Go context cancellation
- **Goroutine Safe**: Client can be safely used across multiple goroutines
- **Memory Efficient**: Optimized for Go's garbage collector
- **Native Types**: Uses Go's native types and error handling patterns

## Requirements

- Go 1.23.5 or later
- Valid Laserstream API key

## Examples Directory

See [`./examples/`](./examples/) for complete working examples:

- [`account-sub.go`](./examples/account-sub.go) - Account subscriptions
- [`transaction-sub.go`](./examples/transaction-sub.go) - Transaction filtering  
- [`block-sub.go`](./examples/block-sub.go) - Block data streaming
- [`slot-sub.go`](./examples/slot-sub.go) - Slot progression
- [`channel-options-example.go`](./examples/channel-options-example.go) - Performance tuning
- [`stream-write-example.go`](./examples/stream-write-example.go) - Dynamic updates
- [`unary-methods.go`](./examples/unary-methods.go) - Unary RPCs (GetSlot, GetLatestBlockhash, ...)