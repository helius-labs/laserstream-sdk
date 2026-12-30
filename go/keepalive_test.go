package laserstream

import (
	"testing"
	"time"
)

func TestKeepaliveParamsDefaultsWhenChannelOptionsNil(t *testing.T) {
	got := keepaliveParams(nil)
	if got.Time != 30*time.Second {
		t.Fatalf("Time = %v, want 30s", got.Time)
	}
	if got.Timeout != 5*time.Second {
		t.Fatalf("Timeout = %v, want 5s", got.Timeout)
	}
	if !got.PermitWithoutStream {
		t.Fatal("PermitWithoutStream = false, want true when ChannelOptions is nil")
	}
}

func TestKeepaliveParamsRespectsExplicitChannelOptions(t *testing.T) {
	t.Run("explicit false", func(t *testing.T) {
		got := keepaliveParams(&ChannelOptions{
			PermitWithoutStream: false,
		})
		if got.Time != 30*time.Second {
			t.Fatalf("Time = %v, want 30s", got.Time)
		}
		if got.Timeout != 5*time.Second {
			t.Fatalf("Timeout = %v, want 5s", got.Timeout)
		}
		if got.PermitWithoutStream {
			t.Fatal("PermitWithoutStream = true, want false")
		}
	})

	t.Run("custom values", func(t *testing.T) {
		got := keepaliveParams(&ChannelOptions{
			KeepaliveTimeSecs:    15,
			KeepaliveTimeoutSecs: 10,
			PermitWithoutStream:  true,
		})
		if got.Time != 15*time.Second {
			t.Fatalf("Time = %v, want 15s", got.Time)
		}
		if got.Timeout != 10*time.Second {
			t.Fatalf("Timeout = %v, want 10s", got.Timeout)
		}
		if !got.PermitWithoutStream {
			t.Fatal("PermitWithoutStream = false, want true")
		}
	})
}
