package agent

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestConversationDriverSubmitReportsQueuedPrompt(t *testing.T) {
	t.Parallel()
	d := NewConversationDriver(DriverOptions{}, nil, ConversationLineage{})

	if d.Submit("", nil, SubmitMeta{SubmissionID: "empty-1"}) {
		t.Fatal("Submit(empty) = true, want false")
	}
	if drain := d.drainForRun(); drain.Message != nil || len(drain.SubmissionIDs) != 0 {
		t.Fatalf("empty Submit delivered %+v, want nothing queued", drain)
	}

	if !d.Submit("first", nil, SubmitMeta{SubmissionID: "sub-1"}) {
		t.Fatal("Submit(prompt) = false, want true")
	}
	if !d.Submit("image only", []ImageBlock{{ID: "img-1"}}, SubmitMeta{SubmissionID: "sub-2"}) {
		t.Fatal("Submit(image only) = false, want true")
	}
	drain := d.drainForRun()
	if drain.Message == nil {
		t.Fatal("queued prompts produced no delivery")
	}
	if want := []string{"sub-1", "sub-2"}; !slices.Equal(drain.SubmissionIDs, want) {
		t.Fatalf("drain submission ids = %v, want %v", drain.SubmissionIDs, want)
	}
}

func TestConversationDriverSubmitAfterCloseReportsRejection(t *testing.T) {
	t.Parallel()
	d := NewConversationDriver(DriverOptions{}, nil, ConversationLineage{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d.Close(ctx)

	if d.Submit("after close", nil, SubmitMeta{SubmissionID: "sub-closed"}) {
		t.Fatal("Submit after Close = true, want false")
	}
	if drain := d.drainForRun(); drain.Message != nil || len(drain.SubmissionIDs) != 0 {
		t.Fatalf("closed Submit delivered %+v, want nothing queued", drain)
	}
}
