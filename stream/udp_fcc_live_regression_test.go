package stream

import (
	"bytes"
	"context"
	"errors"
	"net"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func TestLiveRegressionFCCIDRReleasesRemainingPackets(t *testing.T) {
	for _, withConn := range []bool{false, true} {
		name := "without-connection"
		if withConn {
			name = "with-connection"
		}
		t.Run(name, func(t *testing.T) {
			h := newLiveRegressionHub()
			defer h.Close()
			h.fccState = FCC_STATE_MCAST_ACTIVE
			h.videoPID.Store(0x100)
			var conn *net.UDPConn
			if withConn {
				var err error
				conn, err = net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				h.fccConn = conn
			}

			idr := make([]byte, 188)
			copy(idr, []byte{0x47, 0x01, 0x00, 0x10, 0x00, 0x00, 0x00, 0x01, 0x65})
			refs := []*BufferRef{NewBufferRef(idr), NewBufferRef([]byte{1}), NewBufferRef([]byte{2})}
			for i, ref := range refs {
				ref.Get()
				defer ref.Put()
				if i+1 < len(refs) {
					ref.next = refs[i+1]
				}
			}
			h.fccPendingListHead = refs[0]
			h.fccPendingListTail = refs[len(refs)-1]
			atomic.StoreInt32(&h.fccPendingCount, int32(len(refs)))
			client := &hubClient{connID: "viewer", ch: make(chan *BufferRef, 4)}
			h.Clients[client.connID] = client

			h.fccHandleMcastActive()

			if got := len(client.ch); got != 1 {
				t.Errorf("delivered %d packets after IDR, want 1", got)
			}
			for len(client.ch) > 0 {
				(<-client.ch).Put()
			}
			for i, ref := range refs {
				if got := atomic.LoadInt32(&ref.refCount); got != 1 {
					t.Errorf("packet %d has %d references after transition, want 1", i, got)
				}
			}
			if h.fccPendingListHead != nil || h.fccPendingListTail != nil || atomic.LoadInt32(&h.fccPendingCount) != 0 {
				t.Error("FCC transition retained pending packets")
			}
			if h.fccState != FCC_STATE_INIT || h.fccConn != nil {
				t.Error("FCC transition did not release its connection and reset state")
			}
			if conn != nil {
				_, err := conn.WriteToUDP([]byte{1}, conn.LocalAddr().(*net.UDPAddr))
				if !errors.Is(err, net.ErrClosed) {
					t.Errorf("FCC connection remains usable after transition: %v", err)
				}
			}
		})
	}
}

func TestLiveRegressionFCCInitialTablesOwnTheirData(t *testing.T) {
	h := newLiveRegressionHub()
	defer h.Close()
	h.fccEnabled.Store(true)
	h.fccState = FCC_STATE_MCAST_ACTIVE
	pat := bytes.Repeat([]byte{0x11}, 188)
	pmt := bytes.Repeat([]byte{0x22}, 188)
	want := [][]byte{append([]byte(nil), pat...), append([]byte(nil), pmt...)}
	h.patBuffer, h.pmtBuffer = pat, pmt
	client := &hubClient{ch: make(chan *BufferRef, 4)}
	defer safeCloseRefChan(client.ch)
	h.sendInitialToClient(client)
	if got := len(client.ch); got != len(want) {
		t.Fatalf("queued %d table packets, want %d", got, len(want))
	}

	h.procMu.Lock()
	for i := range pat {
		pat[i], pmt[i] = 0x33, 0x44
	}
	h.procMu.Unlock()
	h.cleanupFCC()
	for i, expected := range want {
		ref := <-client.ch
		if !bytes.Equal(ref.data, expected) {
			t.Errorf("initial table %d changed after the source buffer was reused", i)
		}
		ref.Put()
	}
}

func TestLiveRegressionFCCTransitionDuringClientRemoval(t *testing.T) {
	for range 32 {
		h := newLiveRegressionHub()
		h.fccEnabled.Store(true)
		h.fccState = FCC_STATE_MCAST_REQUESTED
		client := &hubClient{connID: "viewer", ch: make(chan *BufferRef, 4), fccState: FCC_STATE_MCAST_REQUESTED}
		h.Clients[client.connID] = client
		ref := NewBufferRef(make([]byte, 188))
		ref.data[0] = 0x47
		ref.Source = SourceMulticast
		ref.Get()
		client.mu.Lock()
		h.Wg.Go(h.run)
		h.Wg.Go(func() { h.broadcastRef(ref) })
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if !h.WaitForPlaying(ctx) {
			client.mu.Unlock()
			cancel()
			h.Close()
			ref.Put()
			t.Fatal("broadcast did not publish readiness")
		}
		cancel()
		h.RemoveCh <- client.connID
		deadline := time.Now().Add(3 * time.Second)
		removing := false
		for time.Now().Before(deadline) {
			if !h.Mu.TryLock() {
				removing = true
				break
			}
			h.Mu.Unlock()
			runtime.Gosched()
		}
		client.mu.Unlock()
		if !removing {
			h.Close()
			ref.Put()
			t.Fatal("client removal did not acquire the hub lock")
		}
		done := make(chan struct{})
		go func() { h.Close(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("FCC broadcast and client removal blocked hub cleanup")
		}
		if got := atomic.LoadInt32(&ref.refCount); got != 1 {
			t.Errorf("transition left %d references, want only the test reference", got)
		}
		ref.Put()
	}
}
