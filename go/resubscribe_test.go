package laserstream

import (
	"fmt"
	"net"
	"reflect"
	"testing"
	"time"

	pb "github.com/helius-labs/laserstream-sdk/go/v2/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Answers every Subscribe with one slot update for its "slots-*" filter and keeps the stream
// open, passing on the FromSlot it was opened with and the requests written to it later.
type openStreamServer struct {
	pb.UnimplementedGeyserServer
	fromSlots chan *uint64
	writes    chan *pb.SubscribeRequest
}

func (s *openStreamServer) Subscribe(stream pb.Geyser_SubscribeServer) error {
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	s.fromSlots <- req.FromSlot
	update := &pb.SubscribeUpdate{UpdateOneof: &pb.SubscribeUpdate_Slot{Slot: &pb.SubscribeUpdateSlot{Slot: trackedSlot}}}
	for name := range req.Slots {
		update.Filters = append(update.Filters, name)
	}
	if err := stream.Send(update); err != nil {
		return err
	}
	for {
		req, err := stream.Recv()
		if err != nil {
			return err
		}
		s.writes <- req
	}
}

func startOpenStreamServer(t *testing.T) (*openStreamServer, *Client) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &openStreamServer{fromSlots: make(chan *uint64, 32), writes: make(chan *pb.SubscribeRequest, 32)}
	srv := grpc.NewServer()
	pb.RegisterGeyserServer(srv, server)
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)

	client := NewClient(NewLaserstreamConfig("http://"+lis.Addr().String(), ""))
	t.Cleanup(client.Close)
	return server, client
}

func slotsRequest(name string) *SubscribeRequest {
	return &SubscribeRequest{Slots: map[string]*SubscribeRequestFilterSlots{name: {}}}
}

func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("no %s after 5 seconds", what)
		panic("unreachable")
	}
}

// Checks that a write is accepted and arrives on the open stream.
func assertWriteArrives(t *testing.T, server *openStreamServer, client *Client, name string) {
	t.Helper()
	if err := client.Write(slotsRequest(name)); err != nil {
		t.Fatalf("Write on the new subscription: %v", err)
	}
	if req := receive(t, server.writes, "write on the server"); req.Slots[name] == nil {
		t.Fatalf("server got slots %v, want %s", req.Slots, name)
	}
}

var stopMethods = map[string]func(*Client){
	"Unsubscribe": (*Client).Unsubscribe,
	"Close":       (*Client).Close,
}

// The old subscription is still in its callback when the new one is made, so it always
// finishes after it.
func TestSubscribeAgainFromTheCallback(t *testing.T) {
	for name, stop := range stopMethods {
		t.Run(name, func(t *testing.T) {
			server, client := startOpenStreamServer(t)
			updates := make(chan *SubscribeUpdate, 1)
			subscribed := make(chan error, 1)
			err := client.Subscribe(slotsRequest("slots-1"), func(*SubscribeUpdate) {
				stop(client)
				subscribed <- client.Subscribe(slotsRequest("slots-2"), func(u *SubscribeUpdate) { updates <- u }, nil)
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := receive(t, subscribed, "second Subscribe"); err != nil {
				t.Fatal(err)
			}
			receive(t, updates, "update on the new subscription")
			assertWriteArrives(t, server, client, "slots-3")
		})
	}
}

// Here the old subscription is waiting for the next message. Nothing of it may show up in
// the new one: neither its resume slot nor its updates.
func TestSubscribeAgainRightAfterStopping(t *testing.T) {
	for name, stop := range stopMethods {
		t.Run(name, func(t *testing.T) {
			server, client := startOpenStreamServer(t)
			for n := 1; n <= 10; n++ {
				filter := fmt.Sprintf("slots-%d", n)
				updates := make(chan *SubscribeUpdate, 1)
				if err := client.Subscribe(slotsRequest(filter), func(u *SubscribeUpdate) { updates <- u }, nil); err != nil {
					t.Fatal(err)
				}
				if got := receive(t, updates, "update").Filters; len(got) != 1 || got[0] != filter {
					t.Fatalf("update filters = %v, want %s", got, filter)
				}
				if fromSlot := <-server.fromSlots; fromSlot != nil {
					t.Fatalf("subscription %d was sent with FromSlot %d, want none", n, *fromSlot)
				}
				assertWriteArrives(t, server, client, filter+"-written")
				stop(client)
			}
		})
	}
}

// The consumer dropped the first channel, so the old callback never returns.
func TestSubscribeAgainWithBlockedCallback(t *testing.T) {
	for name, stop := range stopMethods {
		t.Run(name, func(t *testing.T) {
			server, client := startOpenStreamServer(t)
			entered := make(chan struct{})
			abandoned := make(chan *SubscribeUpdate)
			err := client.Subscribe(slotsRequest("slots-1"), func(u *SubscribeUpdate) {
				close(entered)
				abandoned <- u
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			receive(t, entered, "first update")
			stop(client)

			updates := make(chan *SubscribeUpdate, 1)
			if err := client.Subscribe(slotsRequest("slots-2"), func(u *SubscribeUpdate) { updates <- u }, nil); err != nil {
				t.Fatal(err)
			}
			receive(t, updates, "update on the new subscription")
			assertWriteArrives(t, server, client, "slots-3")
		})
	}
}

// A retry of the new subscription must not resume from the slot the old one had reached.
func TestSubscribeAgainForgetsTheTrackedSlot(t *testing.T) {
	server, endpoint := startOutOfRangeServer(t, func(n int) (uint64, error) {
		if n == 1 {
			return trackedSlot, status.Error(codes.Unavailable, "restart")
		}
		return 0, status.Error(codes.Unavailable, "restart")
	})
	client := NewClient(NewLaserstreamConfig(endpoint, ""))
	defer client.Close()

	updates := make(chan *SubscribeUpdate, 1)
	if err := client.Subscribe(slotsRequest("slots"), func(u *SubscribeUpdate) { updates <- u }, nil); err != nil {
		t.Fatal(err)
	}
	receive(t, updates, "update")
	client.Unsubscribe()
	if err := client.Subscribe(slotsRequest("slots"), nil, nil); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 3; n++ {
		<-server.subscribed
	}

	if got := server.fromSlots(); !reflect.DeepEqual(got, []*uint64{nil, nil, nil}) {
		t.Fatalf("from slots = %v, want none", got)
	}
}
