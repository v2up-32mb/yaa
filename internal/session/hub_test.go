package session

import (
	"sync"
	"testing"
)

func TestHubPublishSubscribe(t *testing.T) {
	h := NewHub(nil)
	s := h.Subscribe()
	h.Publish("hello")
	got, ok := <-s.Events()
	if !ok || got != "hello" {
		t.Fatalf("got=%v ok=%v", got, ok)
	}
	h.Unsubscribe(s)
	if _, ok := <-s.Events(); ok {
		t.Fatal("events should be closed after unsubscribe")
	}
}

func TestHubSlowSubscriberDropped(t *testing.T) {
	h := NewHub(nil)
	s := h.Subscribe()
	// 填满缓冲后多发一个，触发 drop。
	for i := 0; i < hubBufSize; i++ {
		h.Publish(i)
	}
	h.Publish("overflow") // 此时队列已满，该订阅者被注销。
	if !s.IsClosed() {
		t.Fatal("slow subscriber should be dropped")
	}
}

func TestHubCloseBroadcasts(t *testing.T) {
	h := NewHub(nil)
	s1, s2 := h.Subscribe(), h.Subscribe()
	var wg sync.WaitGroup
	wg.Add(2)
	got := make([]any, 0, 4)
	var mu sync.Mutex
	recv := func(s *Subscriber) {
		defer wg.Done()
		for ev := range s.Events() {
			mu.Lock()
			got = append(got, ev)
			mu.Unlock()
		}
	}
	go recv(s1)
	go recv(s2)
	h.Publish("a")
	h.Close("end")
	wg.Wait()
	if len(got) != 4 {
		t.Fatalf("expected a+end x2 subs=4, got %v", got)
	}
}

func TestHubPublishAfterCloseNoop(t *testing.T) {
	h := NewHub(nil)
	s := h.Subscribe()
	h.Close("end")
	h.Publish("late")
	// Close 投递 end；late 不应再入队。
	var saw int
	for range s.Events() {
		saw++
	}
	if saw != 1 {
		t.Fatalf("expected 1 (end), got %d", saw)
	}
}

func TestHubCurrentSeq(t *testing.T) {
	h := NewHub(nil)
	if h.CurrentSeq() != 0 {
		t.Fatal("initial seq should be 0")
	}
	h.Publish("a")
	if h.CurrentSeq() != 1 {
		t.Fatalf("after 1 publish, seq should be 1, got %d", h.CurrentSeq())
	}
	h.Publish("b")
	if h.CurrentSeq() != 2 {
		t.Fatalf("after 2 publishes, seq should be 2, got %d", h.CurrentSeq())
	}
}

func TestHubReplaySince(t *testing.T) {
	h := NewHub(nil)
	h.Publish("a") // seq=1
	h.Publish("b") // seq=2
	h.Publish("c") // seq=3

	// fromSeq=0 返回 nil
	if got := h.ReplaySince(0); got != nil {
		t.Fatalf("fromSeq=0 should return nil, got %v", got)
	}
	// fromSeq=curSeq 返回 nil
	if got := h.ReplaySince(3); got != nil {
		t.Fatalf("fromSeq=curSeq should return nil, got %v", got)
	}
	// fromSeq=1 返回 seq=2,3
	got := h.ReplaySince(1)
	if len(got) != 2 {
		t.Fatalf("expected 2 frames, got %d", len(got))
	}
	if got[0].Seq != 2 || got[0].Event != "b" {
		t.Errorf("frame[0] wrong: %+v", got[0])
	}
	if got[1].Seq != 3 || got[1].Event != "c" {
		t.Errorf("frame[1] wrong: %+v", got[1])
	}
	// fromSeq=2 返回 seq=3
	got2 := h.ReplaySince(2)
	if len(got2) != 1 || got2[0].Seq != 3 {
		t.Fatalf("expected [3], got %v", got2)
	}
}

func TestHubReplaySinceRingWrap(t *testing.T) {
	h := NewHub(nil)
	// 写入超过 hubRingSize 帧，触发环形缓冲视窗滚动。
	for i := 0; i < hubRingSize+10; i++ {
		h.Publish(i)
	}
	curSeq := h.CurrentSeq() // = hubRingSize+10
	minSeq := curSeq - hubRingSize + 1

	// fromSeq 比最旧帧还旧（超出缓冲范围），返回 nil。
	if got := h.ReplaySince(0); got != nil {
		t.Fatal("fromSeq=0 should return nil")
	}
	// fromSeq = minSeq-2 （超出范围）返回 nil。
	if minSeq >= 2 {
		if got := h.ReplaySince(minSeq - 2); got != nil {
			t.Fatalf("out-of-range fromSeq should return nil, got %v", got)
		}
	}
	// fromSeq = minSeq-1 正好在边界内，返回全部缓存帧。
	got := h.ReplaySince(minSeq - 1)
	if len(got) != hubRingSize {
		t.Fatalf("expected %d frames, got %d", hubRingSize, len(got))
	}
	// 验证帧序号升序。
	for i := 1; i < len(got); i++ {
		if got[i].Seq <= got[i-1].Seq {
			t.Fatalf("frames not in order at index %d: %d <= %d", i, got[i].Seq, got[i-1].Seq)
		}
	}
}
