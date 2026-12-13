package stream

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newLiveRegressionHub() *StreamHub {
	ctx, cancel := context.WithCancel(context.Background())
	h := &StreamHub{
		Clients:          make(map[string]*hubClient),
		AddCh:            make(chan *hubClient, 16),
		RemoveCh:         make(chan string, 16),
		Closed:           make(chan struct{}),
		closeDone:        make(chan struct{}),
		AddrList:         []string{"127.0.0.1:5140"},
		BufPool:          &sync.Pool{New: func() any { return make([]byte, 2048) }},
		rtpSequenceMap:   make(map[uint32]*rtpSeqEntry),
		fccMcastActiveCh: make(chan struct{}, 1),
		ctx:              ctx,
		cancel:           cancel,
	}
	h.stateCond = sync.NewCond(&h.Mu)
	return h
}

func waitLiveRegression(t *testing.T, done <-chan struct{}, message string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal(message)
	}
}

func TestLiveRegressionLastClientClosesHub(t *testing.T) {
	h := newLiveRegressionHub()
	t.Cleanup(h.Close)
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	h.UdpConns = []*net.UDPConn{conn}
	h.AddrList[0] = conn.LocalAddr().String()
	closed := make(chan struct{})
	h.OnEmpty = func(*StreamHub) { close(closed) }
	h.Wg.Go(h.run)
	h.Wg.Go(func() {
		_, _, _ = conn.ReadFromUDP(make([]byte, 188))
	})

	client := &hubClient{connID: "viewer", ch: make(chan *BufferRef, 16)}
	h.AddCh <- client
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		h.Mu.RLock()
		joined := h.Clients[client.connID] == client
		h.Mu.RUnlock()
		if joined {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("viewer did not join")
		}
	}

	ts := make([]byte, 188)
	ts[0] = 0x47
	ref := NewBufferRef(ts)
	ref.Source = SourceMulticast
	h.broadcastRef(ref)
	if !h.WaitForPlaying(ctx) {
		t.Fatal("UDP receiver did not become ready")
	}
	select {
	case ref := <-client.ch:
		if ref == nil {
			t.Fatal("client channel closed before receiving UDP payload")
		}
		if !bytes.Equal(ref.data, ts) {
			t.Error("UDP payload did not reach client")
		}
		ref.Put()
	case <-ctx.Done():
		t.Fatal("client did not receive UDP payload")
	}

	h.RemoveCh <- client.connID
	waitLiveRegression(t, closed, "last viewer did not finish closing the hub")
	h.WaitClosed()
	if !h.IsClosed() {
		t.Error("closed hub was not marked closed")
	}
	if err := conn.SetReadDeadline(time.Now()); err == nil {
		t.Error("UDP socket remained open after cleanup")
	}
	h.cacheMu.Lock()
	cache := h.CacheBuffer
	h.cacheMu.Unlock()
	if cache != nil {
		t.Error("hub retained its initial cache after cleanup")
	}
}

func TestLiveRegressionCloseWaitsForCleanup(t *testing.T) {
	h := newLiveRegressionHub()
	worker := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(worker) }); h.Close() })
	h.Wg.Go(func() { <-worker })
	var callbacks atomic.Int32
	h.OnEmpty = func(*StreamHub) { callbacks.Add(1) }
	done := make(chan struct{}, 16)
	started := make(chan struct{}, 16)
	for i := range 16 {
		go func() {
			started <- struct{}{}
			if i%2 == 0 {
				h.Close()
			} else {
				h.WaitClosed()
			}
			done <- struct{}{}
		}()
	}
	for range 16 {
		<-started
	}
	waitLiveRegression(t, h.Closed, "Close did not mark the hub closing")
	completed := 0
	select {
	case <-done:
		completed++
		t.Error("Close or WaitClosed returned before the worker stopped")
	case <-time.After(20 * time.Millisecond):
	}
	release.Do(func() { close(worker) })
	for range 16 - completed {
		waitLiveRegression(t, done, "concurrent closer did not finish")
	}
	if got := callbacks.Load(); got != 1 {
		t.Errorf("OnEmpty called %d times, want 1", got)
	}
}

func TestLiveRegressionCloseDrainsPendingClients(t *testing.T) {
	h := newLiveRegressionHub()
	t.Cleanup(h.Close)
	clients := []*hubClient{
		{connID: "registered", ch: make(chan *BufferRef, 2)},
		{connID: "pending", ch: make(chan *BufferRef, 2)},
	}
	refs := make([]*BufferRef, 0, len(clients)*2)
	for _, client := range clients {
		ref := NewBufferRef([]byte{0x47})
		ref.Get() // 保留测试引用，避免断言时结构体已被池复用。
		refs = append(refs, ref)
		client.ch <- ref
		pending := NewBufferRef([]byte{0x48})
		pending.Get()
		refs = append(refs, pending)
		client.fccMcastPending = []*BufferRef{pending}
	}
	defer func() {
		for _, ref := range refs {
			ref.Put()
		}
	}()
	h.Clients[clients[0].connID] = clients[0]
	h.AddCh <- clients[1]
	h.Close()
	for _, client := range clients {
		client.mu.Lock()
		closed := client.closed
		pending := len(client.fccMcastPending)
		client.mu.Unlock()
		if !closed || pending != 0 {
			t.Errorf("client %q was not fully cleaned: closed=%t pending=%d", client.connID, closed, pending)
		}
		select {
		case _, ok := <-client.ch:
			if ok {
				t.Errorf("client %q channel still contains data", client.connID)
			}
		default:
			t.Errorf("client %q channel remained open", client.connID)
		}
	}
	if len(h.AddCh) != 0 || len(h.Clients) != 0 {
		t.Error("closed hub retained pending or registered clients")
	}
	for _, ref := range refs {
		if got := atomic.LoadInt32(&ref.refCount); got != 1 {
			t.Errorf("cleanup left %d references, want only the test reference", got)
		}
	}
}

func TestLiveRegressionInitialPacketOwnership(t *testing.T) {
	for _, tc := range []struct {
		name     string
		capacity int
		closed   bool
		canceled bool
		wantSent int
	}{
		{name: "sent", capacity: 4, wantSent: 3},
		{name: "full", capacity: 1, wantSent: 1},
		{name: "closed", capacity: 4, closed: true},
		{name: "canceled", capacity: 4, canceled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newLiveRegressionHub()
			defer h.Close()
			client := &hubClient{ch: make(chan *BufferRef, tc.capacity), closed: tc.closed}
			if tc.closed {
				close(client.ch)
			}
			if tc.canceled {
				h.cancel()
			}
			refs := []*BufferRef{NewBufferRef([]byte{1}), NewBufferRef([]byte{2}), NewBufferRef([]byte{3})}
			for _, ref := range refs {
				ref.Get()
				defer ref.Put()
			}
			h.sendPacketsNonBlocking(client, []*BufferRef{nil, refs[0], refs[1], nil, refs[2]})
			if got := len(client.ch); got != tc.wantSent {
				t.Errorf("queued %d packets, want %d", got, tc.wantSent)
			}
			for range tc.wantSent {
				(<-client.ch).Put()
			}
			for _, ref := range refs {
				if got := atomic.LoadInt32(&ref.refCount); got != 1 {
					t.Errorf("send left %d references, want only the test reference", got)
				}
			}
		})
	}
}

func TestLiveRegressionInitialPacketsConcurrentClose(t *testing.T) {
	h := newLiveRegressionHub()
	defer h.Close()
	for range 100 {
		client := &hubClient{ch: make(chan *BufferRef, 16)}
		packets := make([]*BufferRef, 32)
		for i := range packets {
			packets[i] = NewBufferRef([]byte{0x47})
			packets[i].Get()
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Go(func() {
			<-start
			h.sendPacketsNonBlocking(client, packets)
		})
		wg.Go(func() {
			<-start
			markClientClosed(client)
			safeCloseRefChan(client.ch)
		})
		close(start)
		wg.Wait()
		for _, ref := range packets {
			if got := atomic.LoadInt32(&ref.refCount); got != 1 {
				t.Errorf("concurrent close left %d references, want only the test reference", got)
			}
			ref.Put()
		}
	}
}

func TestLiveRegressionFCCPendingPacketsConcurrentClose(t *testing.T) {
	for range 100 {
		h := newLiveRegressionHub()
		h.fccState = FCC_STATE_MCAST_ACTIVE
		client := &hubClient{connID: "fcc-viewer", ch: make(chan *BufferRef, 16)}
		h.Clients[client.connID] = client
		packets := make([]*BufferRef, 32)
		for i := range packets {
			packets[i] = NewBufferRef([]byte{0x47})
			packets[i].Get()
			if i > 0 {
				packets[i-1].next = packets[i]
			}
		}
		h.fccPendingListHead = packets[0]
		h.fccPendingListTail = packets[len(packets)-1]
		h.fccPendingCount = int32(len(packets))
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Go(func() { <-start; h.fccHandleMcastActive() })
		wg.Go(func() { <-start; h.closeClient(client) })
		close(start)
		wg.Wait()
		h.Close()
		for _, ref := range packets {
			if got := atomic.LoadInt32(&ref.refCount); got != 1 {
				t.Errorf("FCC close left %d references, want only the test reference", got)
			}
			ref.Put()
		}
	}
}

func TestLiveRegressionInitialFCCPackets(t *testing.T) {
	for _, tc := range []struct {
		name        string
		hubState    int
		clientState int
		pending     bool
	}{
		{name: "ordinary-cache"},
		{name: "unicast", hubState: FCC_STATE_UNICAST_ACTIVE, clientState: FCC_STATE_UNICAST_ACTIVE, pending: true},
		{name: "unicast-cache", hubState: FCC_STATE_UNICAST_ACTIVE, clientState: FCC_STATE_UNICAST_ACTIVE},
		{name: "multicast-requested", hubState: FCC_STATE_MCAST_REQUESTED, clientState: FCC_STATE_MCAST_REQUESTED, pending: true},
		{name: "multicast-active", hubState: FCC_STATE_MCAST_ACTIVE, clientState: FCC_STATE_MCAST_ACTIVE},
		{name: "fcc-cache", hubState: FCC_STATE_MCAST_ACTIVE, clientState: FCC_STATE_INIT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newLiveRegressionHub()
			defer h.Close()
			h.fccEnabled.Store(tc.name != "ordinary-cache")
			h.fccState = tc.hubState
			h.CacheBuffer = NewRingBuffer(4)
			cacheRef := NewBufferRef([]byte{0x47})
			cacheRef.Get()
			defer cacheRef.Put()
			h.CacheBuffer.Push(cacheRef)
			var pending *BufferRef
			if tc.pending {
				pending = NewBufferRef([]byte{0x48})
				pending.Get()
				defer pending.Put()
				h.fccPendingListHead = pending
				h.fccPendingListTail = pending
			}
			client := &hubClient{ch: make(chan *BufferRef, 16), fccState: tc.clientState}
			h.sendInitialToClient(client)
			h.Wg.Wait()
			if len(client.ch) == 0 {
				t.Error("initial cache was not sent")
			}
			markClientClosed(client)
			safeCloseRefChan(client.ch)
			h.Close()
			for _, ref := range []*BufferRef{cacheRef, pending} {
				if ref != nil {
					if got := atomic.LoadInt32(&ref.refCount); got != 1 {
						t.Errorf("initial cache left %d references, want only the test reference", got)
					}
				}
			}
		})
	}
}

func TestLiveRegressionReadyCanceledAndClosedWaiters(t *testing.T) {
	for _, event := range []string{"ready", "canceled", "closed"} {
		t.Run(event, func(t *testing.T) {
			for range 32 {
				h := newLiveRegressionHub()
				ctx, cancel := context.WithCancel(context.Background())
				results := make(chan bool, 8)
				for range 8 {
					go func() { results <- h.WaitForPlaying(ctx) }()
				}
				switch event {
				case "ready":
					h.broadcastRef(NewBufferRef([]byte{0x47}))
				case "canceled":
					cancel()
				case "closed":
					h.Close()
				}
				for range 8 {
					select {
					case result := <-results:
						if result != (event == "ready") {
							t.Errorf("%s waiter returned %t", event, result)
						}
					case <-time.After(3 * time.Second):
						cancel()
						h.Close()
						t.Fatal("waiter missed notification")
					}
				}
				cancel()
				h.Close()
			}
		})
	}
}

func TestLiveRegressionClosedOrCanceledHubIsNotReady(t *testing.T) {
	for _, event := range []string{"closed", "canceled"} {
		t.Run(event, func(t *testing.T) {
			h := newLiveRegressionHub()
			defer h.Close()
			h.state.Store(StatePlaying)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if event == "closed" {
				h.Close()
			} else {
				cancel()
			}
			if h.WaitForPlaying(ctx) {
				t.Error("closed hub or canceled request reported ready")
			}
		})
	}
}

func TestLiveRegressionOldCallbackKeepsReplacement(t *testing.T) {
	m := NewMultiChannelHub()
	defer m.Close()
	oldHub, replacement := newLiveRegressionHub(), newLiveRegressionHub()
	key := m.HubKey(oldHub.AddrList[0], nil)
	oldHub.OnEmpty = func(h *StreamHub) { m.RemoveHubSpecific(h, nil) }
	m.Hubs[key] = replacement
	oldHub.Close()
	m.Mu.RLock()
	got := m.Hubs[key]
	m.Mu.RUnlock()
	if got != replacement {
		t.Error("old hub callback removed its replacement")
	}
}

func TestLiveRegressionManagerCloseDoesNotHoldLock(t *testing.T) {
	m := NewMultiChannelHub()
	h := newLiveRegressionHub()
	h.OnEmpty = func(h *StreamHub) { m.RemoveHubSpecific(h, nil) }
	m.Hubs[m.HubKey(h.AddrList[0], nil)] = h
	done := make(chan struct{})
	go func() { m.Close(); close(done) }()
	waitLiveRegression(t, done, "manager waited for cleanup while holding its lock")
	h.WaitClosed()
}

func TestLiveRegressionManagerWaitsBeforeReplacingHub(t *testing.T) {
	m := NewMultiChannelHub()
	h := newLiveRegressionHub()
	ifaces := []string{"live-regression-no-such-interface"}
	key := m.HubKey(h.AddrList[0], ifaces)
	m.Hubs[key] = h
	h.OnEmpty = func(h *StreamHub) { m.RemoveHubSpecific(h, ifaces) }
	worker := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() {
		release.Do(func() { close(worker) })
		m.Close()
	})
	h.Wg.Go(func() { <-worker })
	closed := make(chan struct{})
	go func() { h.Close(); close(closed) }()
	waitLiveRegression(t, h.Closed, "old hub did not begin closing")
	result := make(chan error, 1)
	go func() {
		_, err := m.GetOrCreateHub(h.AddrList[0], ifaces)
		result <- err
	}()
	returned := false
	select {
	case <-result:
		returned = true
		t.Error("replacement was attempted before old hub cleanup completed")
	case <-time.After(20 * time.Millisecond):
	}
	release.Do(func() { close(worker) })
	waitLiveRegression(t, closed, "old cleanup callback could not acquire the manager lock")
	if !returned {
		select {
		case err := <-result:
			if err == nil {
				t.Error("invalid multicast target unexpectedly opened a hub")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("replacement did not resume after old hub cleanup")
		}
	}
}

type liveRegressionRequestContext struct {
	context.Context
	entered chan struct{}
	once    sync.Once
}

func (ctx *liveRegressionRequestContext) Done() <-chan struct{} {
	ctx.once.Do(func() { close(ctx.entered) })
	return ctx.Context.Done()
}

func TestLiveRegressionPendingJoinCanAbort(t *testing.T) {
	for _, event := range []string{"request-canceled", "hub-closed"} {
		t.Run(event, func(t *testing.T) {
			h := newLiveRegressionHub()
			defer h.Close()
			for i := range cap(h.AddCh) {
				h.AddCh <- &hubClient{connID: string(rune('a' + i)), ch: make(chan *BufferRef, 1)}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			observed := &liveRegressionRequestContext{Context: ctx, entered: make(chan struct{})}
			req := httptest.NewRequest(http.MethodGet, "/udp/233.252.0.1:5140", nil).WithContext(observed)
			w := httptest.NewRecorder()
			served := make(chan struct{})
			go func() { h.ServeHTTP(w, req, "video/mpeg", nil); close(served) }()
			waitLiveRegression(t, observed.entered, "request did not reach the full AddCh queue")
			if event == "request-canceled" {
				cancel()
			} else {
				go h.Close()
			}
			waitLiveRegression(t, served, "pending AddCh request could not abort")
			h.Close()
			if event == "hub-closed" && w.Code != http.StatusServiceUnavailable {
				t.Errorf("closed hub returned %d, want %d", w.Code, http.StatusServiceUnavailable)
			}
			if len(h.AddCh) != 0 {
				t.Error("aborted join retained pending clients")
			}
		})
	}
}

func TestLiveRegressionCanceledBeforeJoinClosesEmptyHub(t *testing.T) {
	h := newLiveRegressionHub()
	defer h.Close()
	client := &hubClient{connID: "already-disconnected", ch: make(chan *BufferRef, 1), closed: true}
	h.AddCh <- client
	closed := make(chan struct{})
	h.OnEmpty = func(*StreamHub) { close(closed) }
	h.Wg.Go(h.run)
	waitLiveRegression(t, closed, "canceled first viewer left an empty hub running")
	h.WaitClosed()
	if len(h.Clients) != 0 {
		t.Error("canceled first viewer remained registered")
	}
	if _, ok := <-client.ch; ok {
		t.Error("canceled first viewer channel remained open")
	}
}

func TestLiveRegressionUnknownRemovalClosesEmptyHub(t *testing.T) {
	h := newLiveRegressionHub()
	defer h.Close()
	closed := make(chan struct{})
	h.OnEmpty = func(*StreamHub) { close(closed) }
	h.Wg.Go(h.run)

	h.RemoveCh <- "never-registered"

	waitLiveRegression(t, closed, "empty hub leaked after an unregistered client left")
	h.WaitClosed()
}

func TestLiveRegressionClosedClientKeepsQueuedPeer(t *testing.T) {
	h := newLiveRegressionHub()
	defer h.Close()
	closed := make(chan struct{})
	h.OnEmpty = func(*StreamHub) { close(closed) }

	dropped := &hubClient{connID: "dropped", ch: make(chan *BufferRef, 1), closed: true}
	peer := &hubClient{connID: "peer", ch: make(chan *BufferRef, 4)}
	h.AddCh <- dropped
	h.AddCh <- peer
	h.Wg.Go(h.run)

	deadline := time.Now().Add(3 * time.Second)
	for {
		h.Mu.RLock()
		joined := h.Clients[peer.connID] == peer
		h.Mu.RUnlock()
		if joined {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("queued peer was not registered")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-closed:
		t.Fatal("hub closed while a queued peer was joining")
	default:
	}

	h.RemoveCh <- peer.connID
	waitLiveRegression(t, closed, "last peer removal did not close the hub")
	h.WaitClosed()
}

func TestLiveRegressionCanceledJoinBeforeRegisterClosesEmptyHub(t *testing.T) {
	h := newLiveRegressionHub()
	defer h.Close()
	// 无缓冲 AddCh 保证请求只能走 r.Context() 取消分支。
	h.AddCh = make(chan *hubClient)
	closed := make(chan struct{})
	h.OnEmpty = func(*StreamHub) { close(closed) }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	observed := &liveRegressionRequestContext{Context: ctx, entered: make(chan struct{})}
	req := httptest.NewRequest(http.MethodGet, "/udp/233.252.0.1:5140", nil).WithContext(observed)
	w := httptest.NewRecorder()
	served := make(chan struct{})
	go func() { h.ServeHTTP(w, req, "video/mpeg", nil); close(served) }()

	waitLiveRegression(t, observed.entered, "request did not reach the join select")
	cancel()
	waitLiveRegression(t, served, "canceled join did not abort")

	h.Wg.Go(h.run)
	waitLiveRegression(t, closed, "canceled join before registration leaked the hub")
	h.WaitClosed()
	if len(h.AddCh) != 0 {
		t.Error("canceled join retained a pending client")
	}
}

func TestLiveRegressionFinishCloseSignalsWaitersOnPanic(t *testing.T) {
	h := newLiveRegressionHub()
	h.OnEmpty = func(*StreamHub) { panic("on-empty panic") }

	func() {
		defer func() { _ = recover() }()
		h.Close()
	}()

	select {
	case <-h.closeDone:
	default:
		t.Fatal("closeDone was not closed when cleanup panicked")
	}
}
