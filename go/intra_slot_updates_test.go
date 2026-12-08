package laserstream

import (
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"

	pb "github.com/helius-labs/laserstream-sdk/go/v2/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const slotTooOld = "Requested slot 95 is older than the oldest available slot 100. Please request a more recent slot."

const trackedSlot = 1000

// The x-intra-slot-updates and x-disable-geyser-archive values and the FromSlot of one Subscribe call.
type subscribeCall struct {
	intraSlotUpdates []string
	disableArchive   []string
	fromSlot         *uint64
}

// Answers the nth Subscribe (1-based) with reply(n), OUT_OF_RANGE by default, recording each call
// and signaling it on subscribed. A non-zero slot is sent as one update before the error.
type outOfRangeServer struct {
	pb.UnimplementedGeyserServer
	reply      func(n int) (slot uint64, err error)
	mu         sync.Mutex
	subscribes []subscribeCall
	subscribed chan struct{}
}

func (s *outOfRangeServer) Subscribe(stream pb.Geyser_SubscribeServer) error {
	md, _ := metadata.FromIncomingContext(stream.Context())
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.subscribes = append(s.subscribes, subscribeCall{md.Get("x-intra-slot-updates"), md.Get("x-disable-geyser-archive"), req.FromSlot})
	n := len(s.subscribes)
	s.mu.Unlock()
	s.subscribed <- struct{}{}
	slot, err := uint64(0), status.Error(codes.OutOfRange, slotTooOld)
	if s.reply != nil {
		slot, err = s.reply(n)
	}
	if slot != 0 {
		update := &pb.SubscribeUpdate{
			Filters:     []string{"slots"},
			UpdateOneof: &pb.SubscribeUpdate_Slot{Slot: &pb.SubscribeUpdateSlot{Slot: slot}},
		}
		if err := stream.Send(update); err != nil {
			return err
		}
	}
	return err
}

func (s *outOfRangeServer) recorded() []subscribeCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]subscribeCall(nil), s.subscribes...)
}

func (s *outOfRangeServer) fromSlots() []*uint64 {
	var slots []*uint64
	for _, call := range s.recorded() {
		slots = append(slots, call.fromSlot)
	}
	return slots
}

func slotPtr(slot uint64) *uint64 { return &slot }

func TestIntraSlotSubscriptionSendsTheHeaderAndStopsAtOutOfRange(t *testing.T) {
	server, endpoint := startOutOfRangeServer(t, nil)
	cfg := NewLaserstreamConfig(endpoint, "")
	cfg.IntraSlotUpdates = true
	errs := make(chan error, 1)
	client := subscribeFrom(t, cfg, slotPtr(95), func(err error) { errs <- err })
	defer client.Close()

	// The error callback fires only when the stream loop gives up, so no retry follows it.
	assertSlotTooOld(t, <-errs)

	subscribes := server.recorded()
	if len(subscribes) != 1 {
		t.Fatalf("subscribes = %d, want 1 (no retry)", len(subscribes))
	}
	if got := subscribes[0]; len(got.intraSlotUpdates) != 1 || got.intraSlotUpdates[0] != "true" || len(got.disableArchive) != 0 {
		t.Fatalf("headers = %+v, want only x-intra-slot-updates: true", got)
	}
}

// A rejected FromSlot must reach the error callback, not turn into a stream from the tip.
func TestDefaultSubscriptionSendsNoHeaderAndStopsAtOutOfRangeFromSlot(t *testing.T) {
	server, endpoint := startOutOfRangeServer(t, nil)
	errs := make(chan error, 1)
	client := subscribeFrom(t, NewLaserstreamConfig(endpoint, ""), slotPtr(95), func(err error) { errs <- err })
	defer client.Close()

	assertSlotTooOld(t, <-errs)

	subscribes := server.recorded()
	if len(subscribes) != 1 {
		t.Fatalf("subscribes = %d, want 1 (no retry)", len(subscribes))
	}
	if got := subscribes[0]; len(got.intraSlotUpdates) != 0 || len(got.disableArchive) != 0 {
		t.Fatalf("headers = %+v, want none", got)
	}
}

// A retryable error before any slot is tracked keeps the caller's FromSlot.
func TestRetryKeepsTheRequestedFromSlot(t *testing.T) {
	server, endpoint := startOutOfRangeServer(t, func(n int) (uint64, error) {
		if n == 1 {
			return 0, status.Error(codes.Unavailable, "restart")
		}
		return 0, status.Error(codes.OutOfRange, slotTooOld)
	})
	errs := make(chan error, 1)
	client := subscribeFrom(t, NewLaserstreamConfig(endpoint, ""), slotPtr(95), func(err error) { errs <- err })
	defer client.Close()

	assertSlotTooOld(t, <-errs)

	if got, want := server.fromSlots(), []*uint64{slotPtr(95), slotPtr(95)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("from slots = %v, want 95 on both attempts", got)
	}
}

// The resume slot the SDK picks after a disconnect can fall out of the replay window
// too; resuming at the tip would skip the slots in between, so that is surfaced as well.
func TestReconnectStopsAtOutOfRangeResumeSlot(t *testing.T) {
	server, endpoint := startOutOfRangeServer(t, func(n int) (uint64, error) {
		if n == 1 {
			return trackedSlot, status.Error(codes.Unavailable, "restart")
		}
		return 0, status.Error(codes.OutOfRange, slotTooOld)
	})
	errs := make(chan error, 1)
	client := subscribeFrom(t, NewLaserstreamConfig(endpoint, ""), nil, func(err error) { errs <- err })
	defer client.Close()

	assertSlotTooOld(t, <-errs)

	// Default commitment is processed, which rewinds ForkDepthSafetyMargin slots.
	want := []*uint64{nil, slotPtr(trackedSlot - ForkDepthSafetyMargin)}
	if got := server.fromSlots(); !reflect.DeepEqual(got, want) {
		t.Fatalf("from slots = %v, want [nil %d]", got, *want[1])
	}
}

// Without a FromSlot the request asked for no replay, so OUT_OF_RANGE is retried as before.
func TestOutOfRangeWithoutFromSlotIsRetried(t *testing.T) {
	server, endpoint := startOutOfRangeServer(t, nil)
	client := subscribeFrom(t, NewLaserstreamConfig(endpoint, ""), nil, func(err error) { t.Errorf("unexpected error: %v", err) })
	defer client.Close()

	<-server.subscribed
	<-server.subscribed

	if got := server.fromSlots(); !reflect.DeepEqual(got, []*uint64{nil, nil}) {
		t.Fatalf("from slots = %v, want none", got)
	}
}

func TestIntraSlotUpdatesAreOffByDefault(t *testing.T) {
	if NewLaserstreamConfig("", "").IntraSlotUpdates {
		t.Fatal("IntraSlotUpdates defaults to true")
	}
}

func assertSlotTooOld(t *testing.T, err error) {
	t.Helper()
	if status.Code(err) != codes.OutOfRange || !strings.Contains(err.Error(), slotTooOld) {
		t.Fatalf("error = %v, want OUT_OF_RANGE with the server's message", err)
	}
}

func startOutOfRangeServer(t *testing.T, reply func(n int) (uint64, error)) (*outOfRangeServer, string) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &outOfRangeServer{reply: reply, subscribed: make(chan struct{}, 8)}
	srv := grpc.NewServer()
	pb.RegisterGeyserServer(srv, server)
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)
	return server, "http://" + lis.Addr().String()
}

func subscribeFrom(t *testing.T, cfg LaserstreamConfig, fromSlot *uint64, onError ErrorCallback) *Client {
	t.Helper()
	client := NewClient(cfg)
	req := &SubscribeRequest{
		Accounts: map[string]*SubscribeRequestFilterAccounts{"accounts": {}},
		FromSlot: fromSlot,
	}
	if err := client.Subscribe(req, func(*SubscribeUpdate) {}, onError); err != nil {
		t.Fatal(err)
	}
	return client
}
