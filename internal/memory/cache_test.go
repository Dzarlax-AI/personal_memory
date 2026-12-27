package memory

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestCache_SetAndGet(t *testing.T) {
	c := NewCache(1 * time.Second)
	data := RecallFactsResult{Facts: []RecallFact{{Text: "hello"}}}

	c.SetRecall("key1", data)

	got, ok := c.GetRecall("key1")
	if !ok {
		t.Fatal("expected cache hit")
	}
	if len(got.Facts) != 1 || got.Facts[0].Text != "hello" {
		t.Errorf("unexpected data: %v", got)
	}
}

func TestCache_Miss(t *testing.T) {
	c := NewCache(1 * time.Second)

	_, ok := c.GetRecall("nonexistent")
	if ok {
		t.Error("expected cache miss")
	}
}

func TestCache_Expiry(t *testing.T) {
	c := NewCache(10 * time.Millisecond)
	c.SetRecall("key1", RecallFactsResult{Facts: []RecallFact{{Text: "hello"}}})

	time.Sleep(20 * time.Millisecond)

	_, ok := c.GetRecall("key1")
	if ok {
		t.Error("expected cache miss after expiry")
	}
}

func TestCache_Invalidate(t *testing.T) {
	c := NewCache(1 * time.Minute)
	c.SetRecall("key1", RecallFactsResult{Facts: []RecallFact{{Text: "hello"}}})

	c.Invalidate()

	_, ok := c.GetRecall("key1")
	if ok {
		t.Error("expected cache miss after invalidate")
	}
}

func TestCache_AcquireRecallDoesNotHoldGlobalLockDuringHitUpdate(t *testing.T) {
	c := NewCache(time.Minute)
	c.SetRecall("blocked", RecallFactsResult{Facts: []RecallFact{{Text: "first"}}})
	c.SetRecall("independent", RecallFactsResult{Facts: []RecallFact{{Text: "second"}}})

	entered := make(chan struct{})
	release := make(chan struct{}, 1)
	defer func() {
		select {
		case release <- struct{}{}:
		default:
		}
	}()
	blockedDone := make(chan error, 1)
	go func() {
		_, _, err := c.AcquireRecall(context.Background(), "blocked", func(*RecallFactsResult) error {
			close(entered)
			<-release
			return nil
		})
		blockedDone <- err
	}()
	<-entered

	independentDone := make(chan error, 1)
	go func() {
		_, _, err := c.AcquireRecall(context.Background(), "independent", func(*RecallFactsResult) error {
			return nil
		})
		independentDone <- err
	}()
	select {
	case err := <-independentDone:
		if err != nil {
			t.Fatalf("independent cache hit failed: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("independent cache hit blocked behind another key's update")
	}

	release <- struct{}{}
	if err := <-blockedDone; err != nil {
		t.Fatalf("blocked cache hit failed: %v", err)
	}
}

func TestRecallCacheSubjectIsolation(t *testing.T) {
	c := NewCache(time.Minute)
	original := RecallFactsResult{Facts: []RecallFact{{Subject: &FactSubject{Scope: "unknown", Context: "original", SourceKind: "client_declared"}}}}
	c.SetRecall("subject", original)
	original.Facts[0].Subject.Context = "caller mutation"
	got, _ := c.GetRecall("subject")
	if got.Facts[0].Subject.Context != "original" {
		t.Fatal("set shared subject")
	}
	got.Facts[0].Subject.Context = "reader mutation"
	again, _ := c.GetRecall("subject")
	if again.Facts[0].Subject.Context != "original" {
		t.Fatal("get shared subject")
	}
}

func TestCacheIsBoundedAndEvictsOldest(t *testing.T) {
	c := NewCache(time.Minute)
	for i := 0; i < maxRecallCacheEntries+10; i++ {
		c.SetRecall(fmt.Sprintf("key-%d", i), RecallFactsResult{})
		time.Sleep(time.Microsecond)
	}
	if got := len(c.recalls); got != maxRecallCacheEntries {
		t.Fatalf("entries = %d, want %d", got, maxRecallCacheEntries)
	}
	if _, ok := c.GetRecall("key-0"); ok {
		t.Fatal("oldest entry was not evicted")
	}
	if _, ok := c.GetRecall(fmt.Sprintf("key-%d", maxRecallCacheEntries+9)); !ok {
		t.Fatal("newest entry was evicted")
	}
}

func TestCachePublishDropsExpiredEntries(t *testing.T) {
	c := NewCache(5 * time.Millisecond)
	c.SetRecall("old", RecallFactsResult{})
	time.Sleep(10 * time.Millisecond)
	c.SetRecall("new", RecallFactsResult{})
	if _, ok := c.recalls["old"]; ok {
		t.Fatal("expired entry was retained")
	}
}
