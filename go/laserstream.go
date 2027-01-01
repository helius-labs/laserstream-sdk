package laserstream

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	pb "github.com/helius-labs/laserstream-sdk/go/v2/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// Constants for reconnect logic
const (
	HardCapReconnectAttempts = 240  // 20 minutes / 5 seconds = 240 attempts
	FixedReconnectIntervalMs = 5000 // 5 seconds fixed interval
	ForkDepthSafetyMargin    = 31   // Max fork depth for processed commitment
)

const goModulePath = "github.com/helius-labs/laserstream-sdk/go/v2"

// SDK metadata values.
const SDKName = "laserstream-go"

var SDKVersion = detectSDKVersion()

func detectSDKVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "devel"
	}
	return sdkVersionFromBuildInfo(info)
}

func sdkVersionFromBuildInfo(info *debug.BuildInfo) string {
	modules := append([]*debug.Module{&info.Main}, info.Deps...)
	for _, module := range modules {
		if !isSDKModulePath(module.Path) {
			continue
		}
		if module.Replace != nil {
			module = module.Replace
		}
		if module.Version != "" && module.Version != "(devel)" {
			return strings.TrimPrefix(module.Version, "v")
		}
	}
	return "devel"
}

func isSDKModulePath(path string) bool {
	return path == goModulePath
}

// IntraSlotUpdatesHeader requests every write of each bank at confirmed and finalized.
const IntraSlotUpdatesHeader = "x-intra-slot-updates"

// Commitment levels
const (
	CommitmentProcessed = 0
	CommitmentConfirmed = 1
	CommitmentFinalized = 2
)

// LaserstreamConfig holds the configuration for the client.
type LaserstreamConfig struct {
	Endpoint             string
	APIKey               string
	MaxReconnectAttempts *int            // nil uses default (240 attempts)
	ChannelOptions       *ChannelOptions // nil uses defaults
	Replay               *bool           // nil => default true; set to pointer false to disable. A FromSlot rejected with OUT_OF_RANGE (the request's, or the resume slot on a reconnect) ends the stream via the error callback
	IntraSlotUpdates     bool            // every write of each bank at confirmed/finalized; retention is limited, so OUT_OF_RANGE is returned without retrying
}

// ChannelOptions configures gRPC channel behavior
type ChannelOptions struct {
	// Connection timeouts
	ConnectTimeoutSecs    int // Default: 10
	MinConnectTimeoutSecs int // Default: 10

	// Message size limits
	MaxRecvMsgSize int // Max message size in bytes for receiving. Default: 1GB
	MaxSendMsgSize int // Max message size in bytes for sending. Default: 32MB

	// Keepalive settings
	KeepaliveTimeSecs    int  // Default: 30
	KeepaliveTimeoutSecs int  // Default: 5
	PermitWithoutStream  bool // Default: true

	// Window sizes for flow control
	InitialWindowSize     int32 // Per-stream window size. Default: 4MB
	InitialConnWindowSize int32 // Connection window size. Default: 8MB

	// Buffer settings
	WriteBufferSize int // Default: 64KB
	ReadBufferSize  int // Default: 64KB
}

// DataCallback defines the function signature for handling received data.
type DataCallback func(data *SubscribeUpdate)

// ErrorCallback defines the function signature for handling errors.
type ErrorCallback func(err error)

// Client manages the connection and subscription to Laserstream.
type Client struct {
	config       LaserstreamConfig
	mu           sync.RWMutex
	subscription *clientSubscription // nil when not subscribed

	// Unary RPC connection (see unary.go). Separate from the subscription's conn
	// because the streaming connection is torn down and re-dialed on every reconnect.
	unaryMu   sync.Mutex
	unaryConn *grpc.ClientConn
}

// clientSubscription holds the state of one Subscribe call across its reconnects. Each call
// gets its own, so a stream loop that outlives Unsubscribe or Close cannot touch the next one.
type clientSubscription struct {
	// Enhanced slot tracking. First in the struct to stay 64-bit aligned for atomic access.
	trackedSlot  uint64
	madeProgress uint64 // atomic bool (0/1)

	config        LaserstreamConfig
	conn          *grpc.ClientConn
	stream        pb.Geyser_SubscribeClient
	mu            sync.RWMutex
	cancel        context.CancelFunc
	dataCallback  DataCallback
	errorCallback ErrorCallback

	// Request management
	originalRequest   *SubscribeRequest
	internalSlotSubID string
	commitmentLevel   int32

	// Bidirectional streaming support
	writeChan     chan *SubscribeRequest
	writeStopChan chan struct{}
}

// NewLaserstreamConfig creates a new LaserstreamConfig with default values.
func NewLaserstreamConfig(endpoint, apiKey string) LaserstreamConfig {
	defaultReplay := true
	return LaserstreamConfig{
		Endpoint: endpoint,
		APIKey:   apiKey,
		Replay:   &defaultReplay,
	}
}

// NewClient creates a new Laserstream client instance.
func NewClient(config LaserstreamConfig) *Client {
	return &Client{config: config}
}

// isTerminal reports whether err ends the subscription instead of reconnecting.
// OUT_OF_RANGE is terminal when the request carried a FromSlot (the caller's, or
// the SDK's resume slot after a reconnect): the slot is outside the replay window,
// and retrying, or dropping FromSlot to resume at the tip, would skip the slots in
// between without telling the caller. It is also terminal with intra-slot updates,
// whose retention is limited.
func (c *clientSubscription) isTerminal(err error, requestedFromSlot bool) bool {
	return status.Code(err) == codes.OutOfRange && (c.config.IntraSlotUpdates || requestedFromSlot)
}

// isReplayEnabled returns the effective replay setting
func (c *clientSubscription) isReplayEnabled() bool {
	if c.config.Replay == nil {
		return true
	}
	return *c.config.Replay
}

// SubscribeWithContext initiates a subscription using the provided context.
// The provided context controls cancellation and deadlines for the stream loop.
func (c *Client) SubscribeWithContext(
	ctx context.Context,
	req *SubscribeRequest,
	dataCallback DataCallback,
	errorCallback ErrorCallback,
) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.subscription != nil {
		return fmt.Errorf("client is already subscribed")
	}

	sub := &clientSubscription{
		config:          c.config,
		originalRequest: proto.Clone(req).(*SubscribeRequest),
		dataCallback:    dataCallback,
		errorCallback:   errorCallback,
		writeChan:       make(chan *SubscribeRequest, 100),
		writeStopChan:   make(chan struct{}),
	}

	// Extract commitment level for reconnection logic
	sub.commitmentLevel = CommitmentProcessed
	if req.Commitment != nil {
		sub.commitmentLevel = int32(*req.Commitment)
	}

	// Generate unique internal slot subscription ID
	sub.internalSlotSubID = fmt.Sprintf("__internal_slot_tracker_%s", strings.ReplaceAll(uuid.New().String(), "-", "")[:8])

	// Add internal slot subscription for tracking only when replay is enabled
	if sub.isReplayEnabled() {
		if sub.originalRequest.Slots == nil {
			sub.originalRequest.Slots = make(map[string]*SubscribeRequestFilterSlots)
		}

		filterByCommitment := true
		interslotUpdates := false
		sub.originalRequest.Slots[sub.internalSlotSubID] = &SubscribeRequestFilterSlots{
			FilterByCommitment: &filterByCommitment,
			InterslotUpdates:   &interslotUpdates,
		}
	}

	// Clear any user-provided FromSlot if replay is disabled
	if !sub.isReplayEnabled() {
		sub.originalRequest.FromSlot = nil
	}

	// Derive a cancelable child context so Close()/Unsubscribe() remain effective
	ctx, cancel := context.WithCancel(ctx)
	sub.cancel = cancel
	c.subscription = sub

	// Start the connection and streaming loop
	go func() {
		defer cancel()
		sub.streamLoop(ctx)

		c.mu.Lock()
		defer c.mu.Unlock()
		// A newer subscription may have taken its place
		if c.subscription == sub {
			c.subscription = nil
		}
	}()

	return nil
}

// Subscribe initiates a subscription to the Laserstream service.
// It delegates to SubscribeWithContext using context.Background().
func (c *Client) Subscribe(
	req *SubscribeRequest,
	dataCallback DataCallback,
	errorCallback ErrorCallback,
) error {
	return c.SubscribeWithContext(context.Background(), req, dataCallback, errorCallback)
}

// Write sends a new subscription request to update the active subscription.
// This allows dynamic modification of the subscription filters.
func (c *Client) Write(req *SubscribeRequest) error {
	c.mu.RLock()
	sub := c.subscription
	c.mu.RUnlock()
	if sub == nil {
		return fmt.Errorf("client is not connected")
	}

	select {
	case sub.writeChan <- req:
		return nil
	case <-time.After(5 * time.Second):
		return fmt.Errorf("write timeout: channel full")
	}
}

// Close terminates the subscription and closes the connection.
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.subscription != nil {
		c.subscription.cancel()
		c.subscription.cleanup()
		c.subscription = nil
	}

	c.closeUnary()
}

// streamLoop handles the main streaming logic with enhanced reconnection
func (c *clientSubscription) streamLoop(ctx context.Context) {
	defer c.cleanup()

	reconnectAttempts := uint32(0)

	// Determine effective max attempts
	maxAttempts := HardCapReconnectAttempts
	if c.config.MaxReconnectAttempts != nil {
		if *c.config.MaxReconnectAttempts < maxAttempts {
			maxAttempts = *c.config.MaxReconnectAttempts
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		// Reset progress flag for this connection attempt
		atomic.StoreUint64(&c.madeProgress, 0)

		// Attempt connection and streaming
		c.mu.RLock()
		requestedFromSlot := c.originalRequest.FromSlot != nil
		c.mu.RUnlock()
		err := c.connectAndStream(ctx)

		if err != nil {
			if c.isTerminal(err, requestedFromSlot) {
				if c.errorCallback != nil {
					c.errorCallback(err)
				}
				return
			}

			// Always increment reconnect attempts first
			reconnectAttempts++

			// If we made progress, reset attempts to 1 (this is the first attempt after progress)
			if atomic.LoadUint64(&c.madeProgress) != 0 {
				reconnectAttempts = 1
			}

			// Log error internally but don't report to consumer until max attempts exhausted
			fmt.Printf("RECONNECT: Connection failed (attempt %d/%d): %v\n", reconnectAttempts, maxAttempts, err)

			// Check if exceeded max reconnect attempts
			if reconnectAttempts >= uint32(maxAttempts) {
				// Only report error to consumer after exhausting all retries
				if c.errorCallback != nil {
					finalErr := fmt.Sprintf("Connection failed after %d attempts: %v", maxAttempts, err)
					c.errorCallback(fmt.Errorf("%s", finalErr))
				}
				return
			}

			// Update request with from_slot for reconnection
			c.updateRequestForReconnection()

			// Wait before next attempt
			select {
			case <-time.After(time.Duration(FixedReconnectIntervalMs) * time.Millisecond):
				continue
			case <-ctx.Done():
				return
			}
		} else {
			// Connection ended gracefully, reset attempts
			reconnectAttempts = 0
		}
	}
}

// connectAndStream establishes connection and handles streaming
func (c *clientSubscription) connectAndStream(ctx context.Context) error {
	// Connect to gRPC service
	conn, err := c.connect(ctx)
	if err != nil {
		return fmt.Errorf("failed to connect: %w", err)
	}

	// Create gRPC client and stream
	geyserClient := pb.NewGeyserClient(conn)

	streamCtx := ctx
	// Create metadata with SDK information and API key
	md := metadata.New(map[string]string{
		"x-sdk-name":    SDKName,
		"x-sdk-version": SDKVersion,
	})
	if c.config.APIKey != "" {
		md.Set("x-token", c.config.APIKey)
	}
	if c.config.IntraSlotUpdates {
		md.Set(IntraSlotUpdatesHeader, "true")
	}
	streamCtx = metadata.NewOutgoingContext(streamCtx, md)

	stream, err := geyserClient.Subscribe(streamCtx)
	if err != nil {
		c.cleanup()
		return fmt.Errorf("failed to create stream: %w", err)
	}

	// Send subscription request
	if err := stream.Send(c.originalRequest); err != nil {
		stream.CloseSend()
		c.cleanup()
		return fmt.Errorf("failed to send subscription request: %w", err)
	}

	c.mu.Lock()
	c.stream = stream
	c.mu.Unlock()

	// Handle streaming messages
	return c.handleStream(ctx, stream)
}

// handleStream processes messages from the stream
func (c *clientSubscription) handleStream(ctx context.Context, stream pb.Geyser_SubscribeClient) error {
	// All Send() calls go through a single goroutine to avoid concurrent
	// stream.Send() which is not safe on gRPC bidirectional streams.
	sendChan := make(chan *SubscribeRequest, 100)
	sendErrChan := make(chan error, 1)

	sendCtx, cancelSend := context.WithCancel(ctx)
	defer cancelSend()

	go func() {
		pingTicker := time.NewTicker(30 * time.Second)
		defer pingTicker.Stop()

		for {
			select {
			case <-sendCtx.Done():
				return
			case <-c.writeStopChan:
				return
			case req := <-c.writeChan:
				if req != nil {
					// Send merged originalRequest (preserves internal slot tracker, strips FromSlot)
					c.mergeSubscribeRequest(req)
					c.mu.RLock()
					sendReq := proto.Clone(c.originalRequest).(*SubscribeRequest)
					c.mu.RUnlock()
					sendReq.FromSlot = nil
					sendReq.Ping = nil

					if err := stream.Send(sendReq); err != nil {
						select {
						case sendErrChan <- err:
						default:
						}
						return
					}
				}
			case req := <-sendChan:
				if req != nil {
					if err := stream.Send(req); err != nil {
						select {
						case sendErrChan <- err:
						default:
						}
						return
					}
				}
			case <-pingTicker.C:
				pingReq := &SubscribeRequest{
					Ping: &SubscribeRequestPing{
						Id: int32(time.Now().UnixMilli()),
					},
				}
				if err := stream.Send(pingReq); err != nil {
					select {
					case sendErrChan <- err:
					default:
					}
					return
				}
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-sendErrChan:
			return fmt.Errorf("send error: %w", err)
		default:
		}

		resp, err := stream.Recv()
		if err != nil {
			if err == io.EOF {
				return fmt.Errorf("stream ended")
			}

			st, ok := status.FromError(err)
			if ok && (st.Code() == codes.Unavailable || st.Code() == codes.DeadlineExceeded) {
				return fmt.Errorf("stream unavailable: %w", err)
			}

			return fmt.Errorf("stream error: %w", err)
		}

		// Handle ping/pong for connection health
		if pingUpdate, ok := resp.UpdateOneof.(*pb.SubscribeUpdate_Ping); ok {
			if pingUpdate.Ping != nil {
				pongReq := &SubscribeRequest{
					Ping: &SubscribeRequestPing{Id: 1},
				}
				select {
				case sendChan <- pongReq:
				default:
					return fmt.Errorf("failed to send pong: send channel full")
				}
			}
			continue
		}

		// Hide any server-side pong updates from user callbacks
		if _, ok := resp.UpdateOneof.(*pb.SubscribeUpdate_Pong); ok {
			continue
		}

		// Track slot updates for reconnection only when replay is enabled
		if slotUpdate, ok := resp.UpdateOneof.(*pb.SubscribeUpdate_Slot); ok {
			if slotUpdate.Slot != nil && c.isReplayEnabled() {
				atomic.StoreUint64(&c.trackedSlot, slotUpdate.Slot.Slot)
			}

			// Check if this slot update is EXCLUSIVELY from our internal subscription
			if c.isReplayEnabled() && len(resp.Filters) == 1 && resp.Filters[0] == c.internalSlotSubID {
				continue // Skip forwarding this message
			}
		}

		// Also track slots from block updates when replay is enabled (for cases where no slot subscription exists)
		if blockUpdate, ok := resp.UpdateOneof.(*pb.SubscribeUpdate_Block); ok {
			if blockUpdate.Block != nil && c.isReplayEnabled() {
				atomic.StoreUint64(&c.trackedSlot, blockUpdate.Block.Slot)
			}
		}

		if footerUpdate, ok := resp.UpdateOneof.(*pb.SubscribeUpdate_BlockFooter); ok {
			if footerUpdate.BlockFooter != nil && c.isReplayEnabled() {
				current := atomic.LoadUint64(&c.trackedSlot)
				if footerUpdate.BlockFooter.Slot > current {
					atomic.StoreUint64(&c.trackedSlot, footerUpdate.BlockFooter.Slot)
				}
			}
		}

		// Clean up internal filter ID from ALL message types (only when replay is enabled)
		if c.isReplayEnabled() {
			cleanedFilters := make([]string, 0, len(resp.Filters))
			for _, filter := range resp.Filters {
				if filter != c.internalSlotSubID {
					cleanedFilters = append(cleanedFilters, filter)
				}
			}
			resp.Filters = cleanedFilters
		}

		// Mark that at least one message was forwarded in this session
		atomic.StoreUint64(&c.madeProgress, 1)

		// Forward to user callback
		if c.dataCallback != nil {
			c.dataCallback(resp)
		}
	}
}

// mergeSubscribeRequest replaces the subscription fields in originalRequest with
// the write request, preserving the internal slot tracker and from_slot.
// This ensures writes survive reconnection, matching JS/Rust SDK behavior.
func (c *clientSubscription) mergeSubscribeRequest(modification *SubscribeRequest) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Save internal slot tracker before replacing slots
	var internalKey string
	var internalVal *SubscribeRequestFilterSlots
	if c.originalRequest.Slots != nil {
		for k, v := range c.originalRequest.Slots {
			if strings.HasPrefix(k, "__internal_slot_tracker_") {
				internalKey = k
				internalVal = v
				break
			}
		}
	}

	// Replace all subscription fields
	c.originalRequest.Accounts = modification.Accounts
	c.originalRequest.Slots = modification.Slots
	c.originalRequest.Transactions = modification.Transactions
	c.originalRequest.TransactionsStatus = modification.TransactionsStatus
	c.originalRequest.Blocks = modification.Blocks
	c.originalRequest.BlocksMeta = modification.BlocksMeta
	c.originalRequest.BlockFooter = modification.BlockFooter
	c.originalRequest.Entry = modification.Entry
	c.originalRequest.AccountsDataSlice = modification.AccountsDataSlice

	// Restore internal slot tracker
	if internalKey != "" && internalVal != nil {
		if c.originalRequest.Slots == nil {
			c.originalRequest.Slots = make(map[string]*SubscribeRequestFilterSlots)
		}
		c.originalRequest.Slots[internalKey] = internalVal
	}

	// Update commitment if specified, and sync commitmentLevel used for reconnection
	if modification.Commitment != nil {
		c.originalRequest.Commitment = modification.Commitment
		c.commitmentLevel = int32(*modification.Commitment)
	}

	// Note: FromSlot and Ping are not replaced — they are connection-specific
}

// updateRequestForReconnection updates the request with from_slot for reconnection
func (c *clientSubscription) updateRequestForReconnection() {
	// Only use from_slot when replay is enabled
	if !c.isReplayEnabled() {
		c.originalRequest.FromSlot = nil
		return
	}

	lastTrackedSlot := atomic.LoadUint64(&c.trackedSlot)

	if lastTrackedSlot > 0 {
		var fromSlot uint64

		// Determine where to resume based on commitment level
		switch c.commitmentLevel {
		case CommitmentProcessed:
			// Processed – always rewind by 31 slots for fork safety
			if lastTrackedSlot > ForkDepthSafetyMargin {
				fromSlot = lastTrackedSlot - ForkDepthSafetyMargin
			} else {
				fromSlot = 0
			}
		case CommitmentConfirmed, CommitmentFinalized:
			// Confirmed/Finalized – resume exactly at tracked slot
			fromSlot = lastTrackedSlot
		default:
			// Default to processed behavior
			if lastTrackedSlot > ForkDepthSafetyMargin {
				fromSlot = lastTrackedSlot - ForkDepthSafetyMargin
			} else {
				fromSlot = 0
			}
		}

		c.originalRequest.FromSlot = &fromSlot
	}
	// Nothing tracked yet: keep the caller's FromSlot, so a retry replays the
	// requested range instead of starting at the tip.
}

// connect establishes a gRPC connection
func (c *clientSubscription) connect(ctx context.Context) (*grpc.ClientConn, error) {
	c.cleanup()

	target, opts, err := dialConfig(c.config)
	if err != nil {
		return nil, err
	}

	conn, err := grpc.DialContext(ctx, target, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to dial: %w", err)
	}

	c.mu.Lock()
	c.conn = conn
	c.mu.Unlock()
	return conn, nil
}

// dialConfig resolves the dial target and gRPC dial options (TLS, keepalive,
// message sizes, window/buffer sizes) from the config. Shared by the
// streaming and unary connections.
func dialConfig(config LaserstreamConfig) (string, []grpc.DialOption, error) {
	endpoint := config.Endpoint

	// Handle production endpoint formats
	var target string
	// useInsecure is set when the endpoint uses the plaintext http:// scheme
	// (e.g. http://localhost:4003 for the chaos proxy). Otherwise we use TLS.
	useInsecure := false
	if strings.HasPrefix(endpoint, "https://") || strings.HasPrefix(endpoint, "http://") {
		// URL format (e.g., https://example.com or http://localhost:4003)
		u, err := url.Parse(endpoint)
		if err != nil {
			return "", nil, fmt.Errorf("error parsing endpoint URL: %w", err)
		}

		useInsecure = u.Scheme == "http"

		// Use the explicit port if present, otherwise default to the
		// scheme's standard port (80 for http, 443 for https).
		if u.Port() != "" {
			target = u.Host
		} else if useInsecure {
			target = u.Hostname() + ":80"
		} else {
			target = u.Hostname() + ":443"
		}
	} else {
		// Simple host:port format (e.g., localhost:4003, example.com:80, example.com)
		if strings.Contains(endpoint, ":") {
			// Already has port
			target = endpoint
		} else {
			// No port, add default 443
			target = endpoint + ":443"
		}
	}

	var opts []grpc.DialOption
	if useInsecure {
		opts = append(opts, grpc.WithTransportCredentials(insecure.NewCredentials()))
	} else {
		creds := credentials.NewClientTLSFromCert(nil, "")
		opts = append(opts, grpc.WithTransportCredentials(creds))
	}

	// Apply channel options with defaults
	channelOpts := config.ChannelOptions
	if channelOpts == nil {
		channelOpts = &ChannelOptions{} // Use all defaults
	}

	// Keepalive parameters
	keepaliveTime := 30 * time.Second
	keepaliveTimeout := 5 * time.Second
	permitWithoutStream := true

	if channelOpts.KeepaliveTimeSecs > 0 {
		keepaliveTime = time.Duration(channelOpts.KeepaliveTimeSecs) * time.Second
	}
	if channelOpts.KeepaliveTimeoutSecs > 0 {
		keepaliveTimeout = time.Duration(channelOpts.KeepaliveTimeoutSecs) * time.Second
	}
	permitWithoutStream = channelOpts.PermitWithoutStream

	opts = append(opts, grpc.WithKeepaliveParams(keepalive.ClientParameters{
		Time:                keepaliveTime,
		Timeout:             keepaliveTimeout,
		PermitWithoutStream: permitWithoutStream,
	}))

	// Message size limits
	maxRecvMsgSize := 1024 * 1024 * 1024 // 1GB default
	maxSendMsgSize := 32 * 1024 * 1024   // 32MB default

	if channelOpts.MaxRecvMsgSize > 0 {
		maxRecvMsgSize = channelOpts.MaxRecvMsgSize
	}
	if channelOpts.MaxSendMsgSize > 0 {
		maxSendMsgSize = channelOpts.MaxSendMsgSize
	}

	// Configure default call options
	opts = append(opts, grpc.WithDefaultCallOptions(
		grpc.MaxCallRecvMsgSize(maxRecvMsgSize),
		grpc.MaxCallSendMsgSize(maxSendMsgSize),
	))

	// Connection parameters
	minConnectTimeout := 10 * time.Second
	if channelOpts.MinConnectTimeoutSecs > 0 {
		minConnectTimeout = time.Duration(channelOpts.MinConnectTimeoutSecs) * time.Second
	}

	opts = append(opts, grpc.WithConnectParams(grpc.ConnectParams{
		Backoff:           backoff.DefaultConfig,
		MinConnectTimeout: minConnectTimeout,
	}))

	// Window sizes
	if channelOpts.InitialWindowSize > 0 {
		opts = append(opts, grpc.WithInitialWindowSize(channelOpts.InitialWindowSize))
	} else {
		opts = append(opts, grpc.WithInitialWindowSize(4*1024*1024)) // 4MB default
	}

	if channelOpts.InitialConnWindowSize > 0 {
		opts = append(opts, grpc.WithInitialConnWindowSize(channelOpts.InitialConnWindowSize))
	} else {
		opts = append(opts, grpc.WithInitialConnWindowSize(8*1024*1024)) // 8MB default
	}

	// Buffer sizes
	if channelOpts.WriteBufferSize > 0 {
		opts = append(opts, grpc.WithWriteBufferSize(channelOpts.WriteBufferSize))
	} else {
		opts = append(opts, grpc.WithWriteBufferSize(64*1024)) // 64KB default
	}

	if channelOpts.ReadBufferSize > 0 {
		opts = append(opts, grpc.WithReadBufferSize(channelOpts.ReadBufferSize))
	}

	return target, opts, nil
}

// Unsubscribe closes the stream and cleans up resources
func (c *Client) Unsubscribe() {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.subscription != nil {
		c.subscription.cancel()
		c.subscription.cleanup()
		c.subscription = nil
	}
}

// cleanup closes connections and streams
func (c *clientSubscription) cleanup() {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Signal write goroutine to stop
	select {
	case c.writeStopChan <- struct{}{}:
	default:
	}

	if c.stream != nil {
		c.stream.CloseSend()
		c.stream = nil
	}
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}
}

// Re-export protobuf types so customers don't need to import yellowstone-grpc directly

// Main request and response types
type (
	SubscribeRequest = pb.SubscribeRequest
	SubscribeUpdate  = pb.SubscribeUpdate
)

// Commitment levels - re-export enum values
const (
	CommitmentLevel_PROCESSED = pb.CommitmentLevel_PROCESSED
	CommitmentLevel_CONFIRMED = pb.CommitmentLevel_CONFIRMED
	CommitmentLevel_FINALIZED = pb.CommitmentLevel_FINALIZED
)

// CommitmentLevel type
type CommitmentLevel = pb.CommitmentLevel

// Helius extension: ATA / token-account expansion control for the
// `TokenAccounts` field on transaction / transactionsStatus filters.
type TokenAccountExpansionControlFlag = pb.TokenAccountExpansionControlFlag

const (
	// Match an owner if it owns a pre OR post token balance on the tx.
	TokenAccountExpansionControlFlag_ALL = pb.TokenAccountExpansionControlFlag_ALL
	// Match an owner whose token balance changed in amount or whose token
	// account was closed.
	TokenAccountExpansionControlFlag_BALANCE_CHANGED = pb.TokenAccountExpansionControlFlag_BALANCE_CHANGED
)

// Filter types for different subscription types
type (
	SubscribeRequestFilterTransactions = pb.SubscribeRequestFilterTransactions
	SubscribeRequestFilterSlots        = pb.SubscribeRequestFilterSlots
	SubscribeRequestFilterAccounts     = pb.SubscribeRequestFilterAccounts
	SubscribeRequestFilterBlocks       = pb.SubscribeRequestFilterBlocks
	SubscribeRequestFilterBlocksMeta   = pb.SubscribeRequestFilterBlocksMeta
	SubscribeRequestFilterBlockFooter  = pb.SubscribeRequestFilterBlockFooter
	SubscribeRequestFilterEntry        = pb.SubscribeRequestFilterEntry
)

// Additional request types
type (
	SubscribeRequestAccountsDataSlice = pb.SubscribeRequestAccountsDataSlice
	SubscribeRequestPing              = pb.SubscribeRequestPing
)

// Account filter types for more advanced filtering
type (
	SubscribeRequestFilterAccountsFilter          = pb.SubscribeRequestFilterAccountsFilter
	SubscribeRequestFilterAccountsFilterMemcmp    = pb.SubscribeRequestFilterAccountsFilterMemcmp
	SubscribeRequestFilterAccountsFilterLamports  = pb.SubscribeRequestFilterAccountsFilterLamports
	SubscribeRequestFilterAccountsFilter_Datasize = pb.SubscribeRequestFilterAccountsFilter_Datasize
)

// All SubscribeUpdate variant types for pattern matching
type (
	SubscribeUpdate_Account           = pb.SubscribeUpdate_Account
	SubscribeUpdate_Slot              = pb.SubscribeUpdate_Slot
	SubscribeUpdate_Transaction       = pb.SubscribeUpdate_Transaction
	SubscribeUpdate_TransactionStatus = pb.SubscribeUpdate_TransactionStatus
	SubscribeUpdate_Block             = pb.SubscribeUpdate_Block
	SubscribeUpdate_BlockMeta         = pb.SubscribeUpdate_BlockMeta
	SubscribeUpdate_BlockFooter       = pb.SubscribeUpdate_BlockFooter
	SubscribeUpdate_EntryUpdateParent = pb.SubscribeUpdate_EntryUpdateParent
	SubscribeUpdate_Entry             = pb.SubscribeUpdate_Entry
	SubscribeUpdate_Ping              = pb.SubscribeUpdate_Ping
	SubscribeUpdate_Pong              = pb.SubscribeUpdate_Pong
)

// Individual update data types
type (
	SubscribeUpdateAccount           = pb.SubscribeUpdateAccount
	SubscribeUpdateSlot              = pb.SubscribeUpdateSlot
	SubscribeUpdateTransaction       = pb.SubscribeUpdateTransaction
	SubscribeUpdateTransactionStatus = pb.SubscribeUpdateTransactionStatus
	SubscribeUpdateBlock             = pb.SubscribeUpdateBlock
	SubscribeUpdateBlockMeta         = pb.SubscribeUpdateBlockMeta
	SubscribeUpdateBlockFooter       = pb.SubscribeUpdateBlockFooter
	SubscribeUpdateEntryUpdateParent = pb.SubscribeUpdateEntryUpdateParent
	SubscribeUpdateEntry             = pb.SubscribeUpdateEntry
	SubscribeUpdatePing              = pb.SubscribeUpdatePing
	SubscribeUpdatePong              = pb.SubscribeUpdatePong
)

// Alpenglow block footer certificate types
type (
	BlockFooterFinalCert       = pb.BlockFooterFinalCert
	BlockFooterSkipRewardCert  = pb.BlockFooterSkipRewardCert
	BlockFooterNotarRewardCert = pb.BlockFooterNotarRewardCert
	BlockFooterVotesAggregate  = pb.BlockFooterVotesAggregate
	BlockFooterSignatureKind   = pb.BlockFooterSignatureKind
)

const BlockFooterSignatureKind_COMPRESSED_BLS12_381_G2 = pb.BlockFooterSignatureKind_COMPRESSED_BLS12_381_G2
