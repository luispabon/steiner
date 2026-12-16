package agent

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestConversationDriverCompactionDoneAfterAdoptionAndSave(t *testing.T) {
	conv := []Message{{Role: MessageRoleUser, Content: "before"}}
	enteredSave := make(chan DriverSnapshot, 1)
	releaseSave := make(chan struct{})
	d := NewConversationDriver(DriverOptions{
		Save: func(_ context.Context, snap DriverSnapshot) error {
			enteredSave <- snap
			<-releaseSave
			return nil
		},
	}, conv, ConversationLineage{})
	d.Start(context.Background())
	defer d.Close(context.Background())

	completed := make(chan struct{}, 1)
	d.RequestCompaction(func(_ context.Context, _ []Message) ([]Message, ConversationLineage, error) {
		next := []Message{{Role: MessageRoleUser, Content: "after"}}
		return next, newConversationLineage(next), nil
	}, func() {
		snap := d.Snapshot()
		if len(snap.Conversation) != 1 || snap.Conversation[0].Content != "after" {
			t.Errorf("callback observed conversation = %+v, want adopted result", snap.Conversation)
		}
		if got := snap.Lineage.FullMessages(); len(got) != 1 || got[0].Content != "after" {
			t.Errorf("callback observed lineage = %+v, want adopted result", got)
		}
		completed <- struct{}{}
	})

	select {
	case snap := <-enteredSave:
		if len(snap.Conversation) != 1 || snap.Conversation[0].Content != "after" {
			t.Fatalf("saved conversation = %+v, want adopted result", snap.Conversation)
		}
	case <-time.After(driverTestTimeout):
		t.Fatal("compaction save did not start")
	}
	select {
	case <-completed:
		t.Fatal("completion ran before save finished")
	default:
	}
	close(releaseSave)
	select {
	case <-completed:
	case <-time.After(driverTestTimeout):
		t.Fatal("completion did not run after save")
	}
}

func TestConversationDriverCompactionDoneOnCloseDrainAndRejection(t *testing.T) {
	d := NewConversationDriver(DriverOptions{}, nil, ConversationLineage{})
	var completed atomic.Int32
	d.RequestCompaction(func(context.Context, []Message) ([]Message, ConversationLineage, error) {
		t.Error("drained compaction function ran")
		return nil, ConversationLineage{}, nil
	}, func() {
		_ = d.Snapshot()
		completed.Add(1)
	})
	d.Close(context.Background())
	waitForCompactionCallbacks(t, &completed, 1)

	d.RequestCompaction(func(context.Context, []Message) ([]Message, ConversationLineage, error) {
		t.Error("rejected compaction function ran")
		return nil, ConversationLineage{}, nil
	}, func() {
		_, _ = d.State()
		completed.Add(1)
	})
	waitForCompactionCallbacks(t, &completed, 2)
}

func TestConversationDriverCompactionDoneAfterInFlightCloseAndQueuedDrain(t *testing.T) {
	started := make(chan struct{})
	var saves atomic.Int32
	d := NewConversationDriver(DriverOptions{Save: func(context.Context, DriverSnapshot) error {
		saves.Add(1)
		return nil
	}}, nil, ConversationLineage{})
	d.Start(context.Background())
	var completed atomic.Int32
	d.RequestCompaction(func(ctx context.Context, _ []Message) ([]Message, ConversationLineage, error) {
		close(started)
		<-ctx.Done()
		return nil, ConversationLineage{}, ctx.Err()
	}, func() { completed.Add(1) })
	select {
	case <-started:
	case <-time.After(driverTestTimeout):
		t.Fatal("in-flight compaction did not start")
	}
	d.RequestCompaction(func(context.Context, []Message) ([]Message, ConversationLineage, error) {
		t.Error("queued compaction ran after close")
		return nil, ConversationLineage{}, nil
	}, func() { completed.Add(1) })
	d.Close(context.Background())
	waitForCompactionCallbacks(t, &completed, 2)
	if got := saves.Load(); got != 2 {
		t.Fatalf("save attempts = %d, want compaction and final settlement saves", got)
	}
}

func TestConversationDriverCompactionDoneOnNoopAndError(t *testing.T) {
	for _, tt := range []struct {
		name string
		fn   compactionFunc
	}{
		{
			name: "no-op",
			fn: func(_ context.Context, conv []Message) ([]Message, ConversationLineage, error) {
				return conv, ConversationLineage{}, nil
			},
		},
		{
			name: "error",
			fn: func(context.Context, []Message) ([]Message, ConversationLineage, error) {
				return nil, ConversationLineage{}, errors.New("compact failed")
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := NewConversationDriver(DriverOptions{Save: func(context.Context, DriverSnapshot) error {
				return errors.New("save failed")
			}}, []Message{{Role: MessageRoleUser, Content: "original"}}, ConversationLineage{})
			d.Start(context.Background())
			completed := make(chan struct{}, 1)
			d.RequestCompaction(tt.fn, func() {
				_ = d.Snapshot()
				completed <- struct{}{}
			})
			select {
			case <-completed:
			case <-time.After(driverTestTimeout):
				t.Fatal("completion did not run after compaction and save attempt")
			}
			d.Close(context.Background())
		})
	}
}

func waitForCompactionCallbacks(t *testing.T, completed *atomic.Int32, want int32) {
	t.Helper()
	deadline := time.After(driverTestTimeout)
	for completed.Load() != want {
		select {
		case <-deadline:
			t.Fatalf("completion calls = %d, want %d", completed.Load(), want)
		default:
			time.Sleep(time.Millisecond)
		}
	}
}
