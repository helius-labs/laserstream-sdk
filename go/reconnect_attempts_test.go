package laserstream

import (
	"net"
	"strings"
	"testing"

	pb "github.com/helius-labs/laserstream-sdk/go/v2/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Answers every Subscribe with update(request), if any, and then drops the connection.
type droppingServer struct {
	pb.UnimplementedGeyserServer
	update     func(req *pb.SubscribeRequest) *pb.SubscribeUpdate
	subscribed chan struct{}
}

func (s *droppingServer) Subscribe(stream pb.Geyser_SubscribeServer) error {
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	s.subscribed <- struct{}{}
	if update := s.update(req); update != nil {
		if err := stream.Send(update); err != nil {
			return err
		}
	}
	return status.Error(codes.Unavailable, "restart")
}

func internalSlotUpdate(req *pb.SubscribeRequest) *pb.SubscribeUpdate {
	for id := range req.Slots {
		if strings.HasPrefix(id, "__internal_slot_tracker_") {
			return &pb.SubscribeUpdate{
				Filters:     []string{id},
				UpdateOneof: &pb.SubscribeUpdate_Slot{Slot: &pb.SubscribeUpdateSlot{Slot: trackedSlot}},
			}
		}
	}
	return nil
}

// The server's answer to the client's own pings.
func pongUpdate(*pb.SubscribeRequest) *pb.SubscribeUpdate {
	return &pb.SubscribeUpdate{UpdateOneof: &pb.SubscribeUpdate_Pong{Pong: &pb.SubscribeUpdatePong{Id: 1}}}
}

// Subscribes with two attempts and a filter that never matches.
func subscribeToDroppingServer(t *testing.T, replay bool, update func(*pb.SubscribeRequest) *pb.SubscribeUpdate) (*droppingServer, chan error) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &droppingServer{update: update, subscribed: make(chan struct{}, 8)}
	srv := grpc.NewServer()
	pb.RegisterGeyserServer(srv, server)
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)

	maxAttempts := 2
	cfg := NewLaserstreamConfig("http://"+lis.Addr().String(), "")
	cfg.MaxReconnectAttempts = &maxAttempts
	cfg.Replay = &replay
	errs := make(chan error, 1)
	client := subscribeFrom(t, cfg, nil, func(err error) { errs <- err })
	t.Cleanup(client.Close)
	return server, errs
}

// A connection that delivers nothing to the user still worked, so it must not use up the
// reconnect attempts: the third Subscribe is past the limit of two.
func TestWorkingConnectionsWithoutMatchesDoNotUseUpReconnectAttempts(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		replay bool
		update func(*pb.SubscribeRequest) *pb.SubscribeUpdate
	}{
		"internal slot updates": {true, internalSlotUpdate},
		"pongs without replay":  {false, pongUpdate},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, errs := subscribeToDroppingServer(t, tc.replay, tc.update)
			for n := 1; n <= 3; n++ {
				select {
				case <-server.subscribed:
				case err := <-errs:
					t.Fatalf("stream ended after %d working connections: %v", n-1, err)
				}
			}
		})
	}
}

// Connections that fail without a single message still count towards the limit.
func TestFailedConnectionsUseUpReconnectAttempts(t *testing.T) {
	t.Parallel()
	server, errs := subscribeToDroppingServer(t, true, func(*pb.SubscribeRequest) *pb.SubscribeUpdate { return nil })

	if err := <-errs; !strings.Contains(err.Error(), "Connection failed after 2 attempts") {
		t.Fatalf("error = %v, want the attempts to run out", err)
	}
	if got := len(server.subscribed); got != 2 {
		t.Fatalf("subscribes = %d, want 2", got)
	}
}
