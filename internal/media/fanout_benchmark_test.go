package media

import (
	"context"
	"sync"
	"testing"
)

func BenchmarkFanoutPublish100Targets(b *testing.B) {
	fanout := NewFanout(64)
	ctx, cancel := context.WithCancel(context.Background())
	var consumers sync.WaitGroup
	for i := 0; i < 100; i++ {
		sub := fanout.Subscribe(ctx)
		consumers.Add(1)
		go func(ch <-chan PSFrame) {
			defer consumers.Done()
			for frame := range ch {
				frame.Release()
			}
		}(sub.C)
	}
	frame := PSFrame{Payload: make([]byte, 1400), Timestamp90k: 90000}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		fanout.Publish(frame)
	}
	b.StopTimer()
	cancel()
	consumers.Wait()
}
