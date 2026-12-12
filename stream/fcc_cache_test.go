package stream

import (
	"bytes"
	"encoding/binary"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestTsRingBufferReadOwnsPacketData(t *testing.T) {
	rb := NewTsRingBuffer(1)
	want := bytes.Repeat([]byte{0x47}, 188)
	rb.Write(want)
	snapshot, next := rb.ReadFrom(0)
	if len(snapshot) != 1 || next != 1 {
		t.Fatalf("read %d packets with next sequence %d", len(snapshot), next)
	}
	snapshot[0][0] = 0x99
	current, _ := rb.ReadFrom(0)
	if !bytes.Equal(current[0], want) {
		t.Error("mutating a reader snapshot changed cached packet data")
	}
	snapshot[0][0] = want[0]
	rb.Write(bytes.Repeat([]byte{0x11}, 188))
	rb.Write(bytes.Repeat([]byte{0x22}, 188))
	if !bytes.Equal(snapshot[0], want) {
		t.Error("ring wrap and buffer reuse changed an earlier snapshot")
	}
}

func TestFCCSessionReadsCoordinateWithCleanup(t *testing.T) {
	manager := NewChannelManager()
	defer manager.Stop()
	manager.cacheSize = 256
	manager.sessionTTL = time.Hour
	channel := manager.GetOrCreate("233.252.0.1:5140")
	session := channel.AddSession("viewer")
	defer channel.RemoveSession(session.ConnID)
	const total = 128
	packet := func(sequence uint64) []byte {
		data := make([]byte, 188)
		binary.BigEndian.PutUint64(data, sequence)
		return data
	}
	channel.AddTsPacket(packet(1))
	sequences := make(chan uint64, 4*total)
	read := func() {
		for _, data := range channel.ReadForSession(session) {
			sequences <- binary.BigEndian.Uint64(data)
		}
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			<-start
			for range 256 {
				read()
				runtime.Gosched()
			}
		})
	}
	wg.Go(func() {
		<-start
		for i := uint64(2); i <= total; i++ {
			channel.AddTsPacket(packet(i))
			runtime.Gosched()
		}
	})
	wg.Go(func() {
		<-start
		for range 256 {
			manager.cleanup()
			runtime.Gosched()
		}
	})
	close(start)
	wg.Wait()
	read()
	close(sequences)
	seen := make(map[uint64]int)
	for sequence := range sequences {
		seen[sequence]++
	}
	for i := uint64(1); i <= total; i++ {
		if got := seen[i]; got != 1 {
			t.Errorf("packet %d read %d times from one shared session, want 1", i, got)
		}
	}
	if manager.Get(channel.ID) != channel || channel.RefCount() != 1 {
		t.Error("cleanup removed an active FCC session")
	}
}
