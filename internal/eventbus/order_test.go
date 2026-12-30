package eventbus

import (
	"sync"
	"testing"

	"polo-agent/internal/protocol"
)

func TestConcurrentToolResultsStayOrdered(t *testing.T) {
	b := New(nil)
	defer b.Close()
	session, off := b.Subscribe("s")
	defer off()
	all, offAll := b.SubscribeAll()
	defer offAll()
	const total = 256
	var wg sync.WaitGroup
	for range total {
		wg.Go(func() {
			b.Publish(protocol.EventEnvelope{SessionID: "s", Type: protocol.EvToolResult})
		})
	}
	wg.Wait()
	for _, stream := range []chan protocol.EventEnvelope{session, all} {
		if n := len(stream); n != total {
			t.Fatalf("received %d/%d events", n, total)
		}
		for seq := range total {
			if ev := <-stream; ev.Seq != int64(seq+1) {
				t.Fatalf("received seq %d, want %d", ev.Seq, seq+1)
			}
		}
	}
}
