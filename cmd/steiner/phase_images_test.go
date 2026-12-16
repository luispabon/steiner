package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/output"
)

// recordingPhaseControl counts the prompts a router routes to it.
type recordingPhaseControl struct {
	mu      sync.Mutex
	submits int
}

func (c *recordingPhaseControl) Submit(string, []agent.ImageBlock) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.submits++
}

func (c *recordingPhaseControl) submitCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.submits
}

func (c *recordingPhaseControl) NotifySteer() {}

func (c *recordingPhaseControl) StopTurn() {}

func (c *recordingPhaseControl) CancelAgent(string, bool) error { return nil }

func (c *recordingPhaseControl) CancelAll() error { return nil }

// mustSeedImage registers an image in store so the next import takes a
// different ID.
func mustSeedImage(t *testing.T, store *agent.ImageStore, content string) agent.ImageRef {
	t.Helper()
	ref, err := store.Import([]byte(content), "image/png", 2, 3)
	if err != nil {
		t.Fatalf("seed image: %v", err)
	}
	return ref
}

// pastedImage returns a steer image block carrying the launching session's ID
// and path plus the pasted bytes.
func pastedImage(id, path, content string) agent.ImageBlock {
	return agent.ImageBlock{
		ID:        id,
		FilePath:  path,
		MediaType: "image/png",
		Data:      base64.StdEncoding.EncodeToString([]byte(content)),
	}
}

func TestImportPhaseSteerUsesReceivingStoreID(t *testing.T) {
	store := agent.NewImageStore(t.TempDir())
	seeded := mustSeedImage(t, store, "phase image")
	if seeded.ID != "img-1" {
		t.Fatalf("seed ID = %q, want img-1", seeded.ID)
	}

	got, err := importPhaseSteer(agent.SteerMessage{
		ID:     "sub-1",
		Text:   "inspect [img-1]",
		Images: []agent.ImageBlock{pastedImage("img-1", "/launch/pasted.png", "pasted bytes")},
	}, store)
	if err != nil {
		t.Fatalf("importPhaseSteer: %v", err)
	}

	if got.ID != "sub-1" {
		t.Fatalf("steer ID = %q, want the submission ID preserved", got.ID)
	}
	if got.Text != "inspect [img-2]" {
		t.Fatalf("text = %q, want inspect [img-2]", got.Text)
	}
	if len(got.Images) != 1 {
		t.Fatalf("images = %+v, want one block", got.Images)
	}
	block := got.Images[0]
	if block.ID != "img-2" {
		t.Fatalf("image ID = %q, want img-2", block.ID)
	}
	if block.FilePath == "/launch/pasted.png" {
		t.Fatal("imported block kept the launching session's file path")
	}

	// The vision path resolves an ID through the store, then reads that file.
	ref, ok := store.Get(block.ID)
	if !ok {
		t.Fatalf("image %q absent from the receiving store", block.ID)
	}
	data, err := os.ReadFile(ref.FilePath)
	if err != nil || !bytes.Equal(data, []byte("pasted bytes")) {
		t.Fatalf("stored bytes = %q, err = %v", data, err)
	}
	seedRef, ok := store.Get(seeded.ID)
	if !ok {
		t.Fatalf("receiving store lost %q", seeded.ID)
	}
	seedData, err := os.ReadFile(seedRef.FilePath)
	if err != nil || string(seedData) != "phase image" {
		t.Fatalf("receiving store's own img-1 = %q, err = %v", seedData, err)
	}
}

func TestImportPhaseSteerImportsEveryImage(t *testing.T) {
	store := agent.NewImageStore(t.TempDir())
	mustSeedImage(t, store, "phase image")

	images := []agent.ImageBlock{
		pastedImage("img-1", "/launch/one.png", "one bytes"),
		pastedImage("img-2", "/launch/two.png", "two bytes"),
	}
	got, err := importPhaseSteer(agent.SteerMessage{
		Text:   "keep [img-1], [img-2] and [img-9]",
		Images: images,
	}, store)
	if err != nil {
		t.Fatalf("importPhaseSteer: %v", err)
	}

	if got.Text != "keep [img-2], [img-3] and [img-9]" {
		t.Fatalf("text = %q, want the attachment markers rewritten", got.Text)
	}
	if len(got.Images) != 2 {
		t.Fatalf("images = %+v, want two blocks", got.Images)
	}
	for i, wantID := range []string{"img-2", "img-3"} {
		if got.Images[i].ID != wantID {
			t.Fatalf("image %d ID = %q, want %q", i, got.Images[i].ID, wantID)
		}
		if got.Images[i].FilePath == images[i].FilePath {
			t.Fatalf("image %d kept the launching session's file path", i)
		}
	}
	assertStoreBytes(t, store, "img-2", "one bytes")
	assertStoreBytes(t, store, "img-3", "two bytes")

	// A failed import must never consume the interactive references.
	if images[0].ID != "img-1" || images[1].ID != "img-2" {
		t.Fatalf("source image IDs = %q, %q, want them unchanged", images[0].ID, images[1].ID)
	}
	if images[0].FilePath != "/launch/one.png" || images[1].FilePath != "/launch/two.png" {
		t.Fatalf("source image paths = %q, %q, want them unchanged", images[0].FilePath, images[1].FilePath)
	}
}

func TestImportPhaseSteerFailsWholeSubmissionOnBadImage(t *testing.T) {
	tests := []struct {
		name  string
		block agent.ImageBlock
	}{
		{
			name:  "missing data",
			block: agent.ImageBlock{ID: "img-2", FilePath: "/launch/missing.png", MediaType: "image/png"},
		},
		{
			name:  "invalid data",
			block: agent.ImageBlock{ID: "img-2", FilePath: "/launch/bad.png", MediaType: "image/png", Data: "not base64"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := agent.NewImageStore(t.TempDir())
			mustSeedImage(t, store, "phase image")
			before := len(store.All())
			images := []agent.ImageBlock{
				pastedImage("img-1", "/launch/good.png", "good bytes"),
				tt.block,
			}

			got, err := importPhaseSteer(agent.SteerMessage{
				Text:   "keep [img-1] and [img-2]",
				Images: images,
			}, store)
			if err == nil {
				t.Fatal("importPhaseSteer accepted a submission with a broken image")
			}
			if !strings.Contains(err.Error(), "img-2") {
				t.Fatalf("error = %q, want it to name img-2", err)
			}
			if got.Text != "" || len(got.Images) != 0 {
				t.Fatalf("failed import returned %+v, want no steer", got)
			}
			if after := len(store.All()); after != before {
				t.Fatalf("store grew from %d to %d on a failed import", before, after)
			}
			if images[0].ID != "img-1" || images[0].FilePath != "/launch/good.png" {
				t.Fatalf("source image = %+v, want the interactive reference unchanged", images[0])
			}
		})
	}
}

func TestImportPhaseSteerRewritesAttachmentMarkers(t *testing.T) {
	store := agent.NewImageStore(t.TempDir())
	mustSeedImage(t, store, "phase image")

	got, err := importPhaseSteer(agent.SteerMessage{
		Text:   "keep [img-1] and attach [img-7]",
		Images: []agent.ImageBlock{pastedImage("img-7", "/launch/seven.png", "seven bytes")},
	}, store)
	if err != nil {
		t.Fatalf("importPhaseSteer: %v", err)
	}

	if got.Text != "keep [img-1] and attach [img-2]" {
		t.Fatalf("text = %q, want only the attachment marker rewritten", got.Text)
	}
	assertStoreBytes(t, store, "img-1", "phase image")
	assertImportedImage(t, store, got.Images, "seven bytes")
}

func TestImportPhaseSteerLeavesOtherMarkersUnchanged(t *testing.T) {
	store := agent.NewImageStore(t.TempDir())

	got, err := importPhaseSteer(agent.SteerMessage{Text: "see [img-1] and [img-9]"}, store)
	if err != nil {
		t.Fatalf("importPhaseSteer: %v", err)
	}

	if got.Text != "see [img-1] and [img-9]" {
		t.Fatalf("text = %q, want the references left alone", got.Text)
	}
	if len(got.Images) != 0 {
		t.Fatalf("images = %+v, want none", got.Images)
	}
	if all := store.All(); len(all) != 0 {
		t.Fatalf("store = %+v, want no registrations", all)
	}
}

func assertStoreBytes(t *testing.T, store *agent.ImageStore, id, want string) {
	t.Helper()
	ref, ok := store.Get(id)
	if !ok {
		t.Fatalf("image %q absent from the phase store", id)
	}
	data, err := os.ReadFile(ref.FilePath)
	if err != nil || string(data) != want {
		t.Fatalf("image %q bytes = %q, err = %v, want %q", id, data, err, want)
	}
}

func TestPhaseDriverImportsSteerQueuedBeforePhase(t *testing.T) {
	store := agent.NewImageStore(t.TempDir())
	mustSeedImage(t, store, "phase image")
	queue := agent.NewSteerQueue()
	queue.Add(agent.SteerMessage{Text: "pre-phase [img-1]", Images: []agent.ImageBlock{pastedImage("img-1", "/launch/pasted.png", "pasted bytes")}})

	h := &phaseHarness{bg: &phaseBackground{}}
	delivered := make(chan agent.Message, 1)
	host := h.host(func(_ context.Context, in agent.DriverRunInput) (agent.DriverRunOutput, error) {
		delivered <- in.Conversation[len(in.Conversation)-1]
		return agent.DriverRunOutput{Conversation: assistantReply("done", in.Conversation)}, nil
	})
	host.images = store
	host.steers = queue

	if _, err := runPhaseOnDriver(context.Background(), h.input(), host); err != nil {
		t.Fatalf("runPhaseOnDriver: %v", err)
	}
	msg := <-delivered
	if !strings.Contains(msg.Content, "pre-phase [img-2]") || strings.Contains(msg.Content, "[img-1]") {
		t.Fatalf("delivered content = %q, want the rewritten pre-phase marker", msg.Content)
	}
	assertImportedImage(t, store, msg.Images, "pasted bytes")
}

func TestPhaseDriverImportsBoundaryDrainedSteerImage(t *testing.T) {
	store := agent.NewImageStore(t.TempDir())
	queue := agent.NewSteerQueue()

	h := &phaseHarness{bg: &phaseBackground{}}
	delivered := make(chan agent.Message, 1)
	host := h.host(func(_ context.Context, in agent.DriverRunInput) (agent.DriverRunOutput, error) {
		queue.Add(agent.SteerMessage{Text: "during [img-7]", Images: []agent.ImageBlock{pastedImage("img-7", "/launch/seven.png", "seven bytes")}})
		delivered <- *in.DrainInbox().Message
		return agent.DriverRunOutput{Conversation: assistantReply("done", in.Conversation)}, nil
	})
	host.images = store
	host.steers = queue

	if _, err := runPhaseOnDriver(context.Background(), h.input(), host); err != nil {
		t.Fatalf("runPhaseOnDriver: %v", err)
	}
	msg := <-delivered
	if msg.Content != "during [img-1]" {
		t.Fatalf("delivered content = %q, want during [img-1]", msg.Content)
	}
	assertImportedImage(t, store, msg.Images, "seven bytes")
}

func TestPhaseDriverAcknowledgesLoneFailedImageOnlySteer(t *testing.T) {
	store := agent.NewImageStore(t.TempDir())
	queue := agent.NewSteerQueue()

	h := &phaseHarness{bg: &phaseBackground{}}
	var runs atomic.Int32
	delivered := make(chan agent.Message, 2)
	host := h.host(func(_ context.Context, in agent.DriverRunInput) (agent.DriverRunOutput, error) {
		if runs.Add(1) == 1 {
			// The correlated image-only steer is the only queued item, so a
			// boundary drain has nothing else in its batch.
			queue.Add(agent.SteerMessage{
				ID:     "sub-lone",
				Images: []agent.ImageBlock{{ID: "img-9", FilePath: "/launch/missing.png", MediaType: "image/png"}},
			})
		}
		delivered <- in.Conversation[len(in.Conversation)-1]
		return agent.DriverRunOutput{Conversation: assistantReply("done", in.Conversation)}, nil
	})
	host.images = store
	host.steers = queue
	steers := make(chan output.SteerReceivedEvent, 4)
	warnings := make(chan string, 4)
	host.events = output.SinkFunc(func(event output.Event) {
		switch payload := event.Payload.(type) {
		case output.SteerReceivedEvent:
			steers <- payload
		case output.ConversationWarningEvent:
			warnings <- payload.Message
		}
	})

	if _, err := runPhaseOnDriver(context.Background(), h.input(), host); err != nil {
		t.Fatalf("runPhaseOnDriver: %v", err)
	}
	if got := runs.Load(); got != 2 {
		t.Fatalf("runs = %d, want the phase prompt and the failed image steer", got)
	}
	<-delivered
	msg := <-delivered
	if !strings.Contains(msg.Content, phaseSteerImageDroppedText) {
		t.Fatalf("delivered content = %q, want the dropped image placeholder", msg.Content)
	}
	if len(msg.Images) != 0 {
		t.Fatalf("delivered images = %+v, want none", msg.Images)
	}
	if all := store.All(); len(all) != 0 {
		t.Fatalf("store = %+v, want no imported images", all)
	}
	select {
	case event := <-steers:
		if len(event.SubmissionIDs) != 1 || event.SubmissionIDs[0] != "sub-lone" {
			t.Fatalf("steer received submission IDs = %v, want [sub-lone]", event.SubmissionIDs)
		}
		if event.Text != phaseSteerImageDroppedText {
			t.Fatalf("steer received text = %q, want the dropped image placeholder", event.Text)
		}
	default:
		t.Fatal("no steer received event acknowledged the failed image-only steer")
	}
	select {
	case warning := <-warnings:
		if !strings.Contains(warning, "not delivered") || !strings.Contains(warning, "img-9") {
			t.Fatalf("warning = %q, want an undelivered steer naming img-9", warning)
		}
	default:
		t.Fatal("no warning emitted for the failed steer image")
	}
}

func TestPhaseDriverKeepsEarlierSteerImageReference(t *testing.T) {
	store := agent.NewImageStore(t.TempDir())
	mustSeedImage(t, store, "phase image")
	queue := agent.NewSteerQueue()

	h := &phaseHarness{bg: &phaseBackground{}}
	first := make(chan agent.Message, 1)
	second := make(chan agent.Message, 1)
	warnings := make(chan string, 8)
	host := h.host(func(_ context.Context, in agent.DriverRunInput) (agent.DriverRunOutput, error) {
		queue.Add(agent.SteerMessage{Text: "first [img-1]", Images: []agent.ImageBlock{pastedImage("img-1", "/launch/one.png", "first bytes")}})
		first <- *in.DrainInbox().Message
		queue.Add(agent.SteerMessage{Text: "reuse [img-2]"})
		second <- *in.DrainInbox().Message
		return agent.DriverRunOutput{Conversation: assistantReply("done", in.Conversation)}, nil
	})
	host.images = store
	host.steers = queue
	host.events = output.SinkFunc(func(event output.Event) {
		if payload, ok := event.Payload.(output.ConversationWarningEvent); ok {
			warnings <- payload.Message
		}
	})

	if _, err := runPhaseOnDriver(context.Background(), h.input(), host); err != nil {
		t.Fatalf("runPhaseOnDriver: %v", err)
	}
	gotFirst := <-first
	if gotFirst.Content != "first [img-2]" {
		t.Fatalf("first steer content = %q, want the rewritten import", gotFirst.Content)
	}
	assertImportedImage(t, store, gotFirst.Images, "first bytes")

	gotSecond := <-second
	if gotSecond.Content != "reuse [img-2]" {
		t.Fatalf("second steer content = %q, want the earlier steer reference kept", gotSecond.Content)
	}
	if len(gotSecond.Images) != 0 {
		t.Fatalf("second steer images = %+v, want none", gotSecond.Images)
	}
	assertStoreBytes(t, store, "img-2", "first bytes")
	assertStoreBytes(t, store, "img-1", "phase image")
	select {
	case warning := <-warnings:
		t.Fatalf("unexpected warning for a resolvable phase reference: %q", warning)
	default:
	}
}

func TestPhaseSteerImporterKeepsSteerOnImageImportFailure(t *testing.T) {
	t.Parallel()
	bad := agent.ImageBlock{ID: "img-9", FilePath: "/launch/missing.png", MediaType: "image/png"}
	tests := []struct {
		name     string
		steer    agent.SteerMessage
		kept     bool
		wantID   string
		wantText string
	}{
		{
			name:     "correlated steer keeps its ID and text",
			steer:    agent.SteerMessage{ID: "sub-1", Text: "keep [img-9]", Images: []agent.ImageBlock{bad}},
			kept:     true,
			wantID:   "sub-1",
			wantText: "keep [img-9]",
		},
		{
			name:     "correlated image-only steer is kept for its ack",
			steer:    agent.SteerMessage{ID: "sub-2", Images: []agent.ImageBlock{bad}},
			kept:     true,
			wantID:   "sub-2",
			wantText: phaseSteerImageDroppedText,
		},
		{
			name:     "untracked steer keeps its text",
			steer:    agent.SteerMessage{Text: "keep [img-9]", Images: []agent.ImageBlock{bad}},
			kept:     true,
			wantText: "keep [img-9]",
		},
		{
			name:  "untracked image-only steer is dropped",
			steer: agent.SteerMessage{Images: []agent.ImageBlock{bad}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := agent.NewImageStore(t.TempDir())
			processed, warnings := phaseSteerImporter(store)([]agent.SteerMessage{tt.steer})
			if len(warnings) != 1 || !strings.Contains(warnings[0], "img-9") {
				t.Fatalf("warnings = %v, want one naming img-9", warnings)
			}
			if !tt.kept {
				if len(processed) != 0 {
					t.Fatalf("processed = %+v, want none", processed)
				}
				return
			}
			if len(processed) != 1 {
				t.Fatalf("processed = %+v, want the steer kept", processed)
			}
			got := processed[0]
			if got.ID != tt.wantID || got.Text != tt.wantText {
				t.Fatalf("kept steer = %+v, want ID %q text %q", got, tt.wantID, tt.wantText)
			}
			if len(got.Images) != 0 {
				t.Fatalf("kept steer images = %+v, want the failed images dropped", got.Images)
			}
			if all := store.All(); len(all) != 0 {
				t.Fatalf("store = %+v, want no imported images", all)
			}
		})
	}
}

func TestPhaseDriverKeepsSteerTextWhenImageImportFails(t *testing.T) {
	store := agent.NewImageStore(t.TempDir())
	queue := agent.NewSteerQueue()
	queue.Add(agent.SteerMessage{
		ID:     "sub-kept",
		Text:   "keep this [img-1]",
		Images: []agent.ImageBlock{{ID: "img-1", FilePath: "/launch/missing.png", MediaType: "image/png"}},
	})

	h := &phaseHarness{bg: &phaseBackground{}}
	var runs atomic.Int32
	delivered := make(chan agent.Message, 1)
	warnings := make(chan string, 4)
	host := h.host(func(_ context.Context, in agent.DriverRunInput) (agent.DriverRunOutput, error) {
		runs.Add(1)
		delivered <- in.Conversation[len(in.Conversation)-1]
		return agent.DriverRunOutput{Conversation: assistantReply("done", in.Conversation)}, nil
	})
	host.images = store
	host.steers = queue
	host.events = output.SinkFunc(func(event output.Event) {
		if payload, ok := event.Payload.(output.ConversationWarningEvent); ok {
			warnings <- payload.Message
		}
	})

	if _, err := runPhaseOnDriver(context.Background(), h.input(), host); err != nil {
		t.Fatalf("runPhaseOnDriver: %v", err)
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("runs = %d, want only the phase prompt", got)
	}
	msg := <-delivered
	if !strings.Contains(msg.Content, "keep this [img-1]") {
		t.Fatalf("delivered content = %q, want the steer text kept", msg.Content)
	}
	if len(msg.Images) != 0 {
		t.Fatalf("delivered images = %+v, want the failed image dropped", msg.Images)
	}
	if all := store.All(); len(all) != 0 {
		t.Fatalf("store = %+v, want no imported images", all)
	}
	select {
	case warning := <-warnings:
		if !strings.Contains(warning, "not delivered") || !strings.Contains(warning, "img-1") {
			t.Fatalf("warning = %q, want an undelivered steer naming img-1", warning)
		}
	default:
		t.Fatal("no warning emitted for the failed steer image")
	}
}

func TestPhaseControlSubmitImportsImageAndCloses(t *testing.T) {
	store := agent.NewImageStore(t.TempDir())
	mustSeedImage(t, store, "phase image")

	h := &phaseHarness{bg: &phaseBackground{}}
	var mu sync.Mutex
	var conversations [][]agent.Message
	started := make(chan struct{})
	release := make(chan struct{})
	host := h.host(func(_ context.Context, in agent.DriverRunInput) (agent.DriverRunOutput, error) {
		mu.Lock()
		conversations = append(conversations, in.Conversation)
		run := len(conversations)
		mu.Unlock()
		if run == 1 {
			close(started)
			<-release
		}
		return agent.DriverRunOutput{Conversation: assistantReply("done", in.Conversation)}, nil
	})
	host.images = store
	warnings := make(chan string, 8)
	inputs := make(chan output.UserInputEvent, 8)
	host.events = output.SinkFunc(func(event output.Event) {
		if payload, ok := event.Payload.(output.ConversationWarningEvent); ok {
			warnings <- payload.Message
		}
		if payload, ok := event.Payload.(output.UserInputEvent); ok {
			inputs <- payload
		}
	})

	var control oneshot.PhaseControl
	in := h.input()
	in.RegisterControl = func(pc oneshot.PhaseControl) func() {
		control = pc
		return func() {}
	}
	done := make(chan error, 1)
	go func() {
		_, err := runPhaseOnDriver(context.Background(), in, host)
		done <- err
	}()
	<-started
	submitter, ok := control.(interface {
		SubmitPhase(interactive.PhaseSubmission) bool
	})
	if !ok {
		t.Fatal("phase control does not accept a submission ID")
	}
	if !submitter.SubmitPhase(interactive.PhaseSubmission{
		Text:         "see [img-1]",
		Images:       []agent.ImageBlock{pastedImage("img-1", "/launch/one.png", "submitted bytes")},
		SubmissionID: "sub-5",
	}) {
		t.Fatal("phase refused accepted image submission")
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runPhaseOnDriver: %v", err)
		}
	case <-time.After(phaseDriverTestTimeout):
		t.Fatal("phase did not finish")
	}

	mu.Lock()
	runs := len(conversations)
	var second []agent.Message
	if runs > 1 {
		second = conversations[1]
	}
	mu.Unlock()
	if runs != 2 {
		t.Fatalf("runs = %d, want the phase prompt and the submitted steer", runs)
	}
	last := second[len(second)-1]
	if !strings.Contains(last.Content, "[img-2]") || strings.Contains(last.Content, "[img-1]") {
		t.Fatalf("submitted content = %q, want the rewritten marker", last.Content)
	}
	assertImportedImage(t, store, last.Images, "submitted bytes")
	select {
	case input := <-inputs:
		if input.SubmissionID != "sub-5" || !strings.Contains(input.Content, "[img-2]") {
			t.Fatalf("user input ack = %+v, want the imported steer with its submission ID", input)
		}
	case <-time.After(phaseDriverTestTimeout):
		t.Fatal("no user input ack for the submitted steer")
	}

	before := len(store.All())
	if submitter.SubmitPhase(interactive.PhaseSubmission{Text: "late [img-2]", Images: []agent.ImageBlock{pastedImage("img-2", "/launch/late.png", "late bytes")}, SubmissionID: "sub-late"}) {
		t.Fatal("closed phase accepted submission")
	}
	if after := len(store.All()); after != before {
		t.Fatalf("closed driver retained %d newly imported images", after-before)
	}
	select {
	case warning := <-warnings:
		if warning != phaseSteerClosedWarning {
			t.Fatalf("late submit warning = %q, want %q", warning, phaseSteerClosedWarning)
		}
	default:
		t.Fatal("late submit was dropped without a warning")
	}
}

func TestPhaseControlSubmitFailsAtomicallyOnBadImage(t *testing.T) {
	store := agent.NewImageStore(t.TempDir())

	h := &phaseHarness{bg: &phaseBackground{}}
	var runs atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	host := h.host(func(_ context.Context, in agent.DriverRunInput) (agent.DriverRunOutput, error) {
		if runs.Add(1) == 1 {
			close(started)
			<-release
		}
		return agent.DriverRunOutput{Conversation: assistantReply("done", in.Conversation)}, nil
	})
	host.images = store
	warnings := make(chan string, 8)
	host.events = output.SinkFunc(func(event output.Event) {
		if payload, ok := event.Payload.(output.ConversationWarningEvent); ok {
			warnings <- payload.Message
		}
	})

	var control oneshot.PhaseControl
	in := h.input()
	in.RegisterControl = func(pc oneshot.PhaseControl) func() {
		control = pc
		return func() {}
	}
	done := make(chan error, 1)
	go func() {
		_, err := runPhaseOnDriver(context.Background(), in, host)
		done <- err
	}()
	<-started
	images := []agent.ImageBlock{
		pastedImage("img-1", "/launch/good.png", "good bytes"),
		{ID: "img-2", FilePath: "/launch/missing.png", MediaType: "image/png"},
	}
	submitter, ok := control.(interface {
		SubmitPhase(interactive.PhaseSubmission) bool
	})
	if !ok {
		t.Fatal("phase control does not accept a submission ID")
	}
	if submitter.SubmitPhase(interactive.PhaseSubmission{Text: "keep [img-1] and [img-2]", Images: images, SubmissionID: "sub-bad-image"}) {
		t.Fatal("phase accepted submission with invalid image")
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runPhaseOnDriver: %v", err)
		}
	case <-time.After(phaseDriverTestTimeout):
		t.Fatal("phase did not finish")
	}

	if got := runs.Load(); got != 1 {
		t.Fatalf("runs = %d, want only the phase prompt", got)
	}
	if all := store.All(); len(all) != 0 {
		t.Fatalf("store = %+v, want no imported images", all)
	}
	if images[0].ID != "img-1" || images[0].FilePath != "/launch/good.png" {
		t.Fatalf("source image = %+v, want the interactive reference unchanged", images[0])
	}
	select {
	case warning := <-warnings:
		if !strings.Contains(warning, "not delivered") || !strings.Contains(warning, "img-2") {
			t.Fatalf("warning = %q, want an undelivered steer naming img-2", warning)
		}
	default:
		t.Fatal("no warning emitted for the failed steer image")
	}
}

func TestPhaseRouterReleaseWithUncomparableSink(t *testing.T) {
	// A phaseControl carries an output.SinkFunc, whose func type cannot be
	// compared. Registering the control by value made the router's release
	// compare two such values and panic, so a phase registers a pointer.
	router := &interactive.PhaseRouter{}
	h := &phaseHarness{bg: &phaseBackground{}}
	host := h.host(func(_ context.Context, in agent.DriverRunInput) (agent.DriverRunOutput, error) {
		return agent.DriverRunOutput{Conversation: assistantReply("done", in.Conversation)}, nil
	})
	host.events = output.SinkFunc(func(output.Event) {})
	in := h.input()
	in.RegisterControl = func(pc oneshot.PhaseControl) func() { return router.Register(pc) }

	if _, err := runPhaseOnDriver(context.Background(), in, host); err != nil {
		t.Fatalf("runPhaseOnDriver: %v", err)
	}

	// The phase's release cleared the router, so a later target gets control.
	target := &recordingPhaseControl{}
	defer router.Register(target)()
	router.Submit("late", nil)
	if got := target.submitCount(); got != 1 {
		t.Fatalf("later target received %d submits, want 1", got)
	}
}

// failingPhaseImageStore delegates to a real store and fails one Import call,
// so a test can exercise the partial-copy rollback.
type failingPhaseImageStore struct {
	*agent.ImageStore
	failAt   int
	imports  int
	imported []string
	removed  []string
}

func (s *failingPhaseImageStore) Import(data []byte, mediaType string, width, height int) (agent.ImageRef, error) {
	if s.imports == s.failAt {
		return agent.ImageRef{}, errors.New("simulated write failure")
	}
	ref, err := s.ImageStore.Import(data, mediaType, width, height)
	if err != nil {
		return ref, err
	}
	s.imports++
	s.imported = append(s.imported, ref.ID)
	return ref, nil
}

func (s *failingPhaseImageStore) Remove(id string) {
	s.removed = append(s.removed, id)
	s.ImageStore.Remove(id)
}

func TestPhaseControlRemovesImagesWhenDriverRefusesSubmission(t *testing.T) {
	store := agent.NewImageStore(t.TempDir())
	driver := agent.NewConversationDriver(agent.DriverOptions{}, nil, agent.ConversationLineage{})
	driver.Close(context.Background())
	control := &phaseControl{driver: driver, images: store}
	images := []agent.ImageBlock{pastedImage("img-1", "/launch/one.png", "one bytes")}

	if control.SubmitPhase(interactive.PhaseSubmission{Text: "see [img-1]", Images: images, SubmissionID: "sub-closed"}) {
		t.Fatal("closed driver accepted submission")
	}
	if got := store.All(); len(got) != 0 {
		t.Fatalf("store = %+v, want refused imports removed", got)
	}
	if images[0].ID != "img-1" || images[0].FilePath != "/launch/one.png" {
		t.Fatalf("source image = %+v, want source unchanged", images[0])
	}
}

func TestPhaseControlSubmitRollsBackPartialImport(t *testing.T) {
	store := &failingPhaseImageStore{ImageStore: agent.NewImageStore(t.TempDir()), failAt: 1}

	h := &phaseHarness{bg: &phaseBackground{}}
	var runs atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	host := h.host(func(_ context.Context, in agent.DriverRunInput) (agent.DriverRunOutput, error) {
		if runs.Add(1) == 1 {
			close(started)
			<-release
		}
		return agent.DriverRunOutput{Conversation: assistantReply("done", in.Conversation)}, nil
	})
	host.images = store
	warnings := make(chan string, 4)
	host.events = output.SinkFunc(func(event output.Event) {
		if payload, ok := event.Payload.(output.ConversationWarningEvent); ok {
			warnings <- payload.Message
		}
	})

	var control oneshot.PhaseControl
	in := h.input()
	in.RegisterControl = func(pc oneshot.PhaseControl) func() {
		control = pc
		return func() {}
	}
	done := make(chan error, 1)
	go func() {
		_, err := runPhaseOnDriver(context.Background(), in, host)
		done <- err
	}()
	<-started
	images := []agent.ImageBlock{
		pastedImage("img-1", "/launch/one.png", "one bytes"),
		pastedImage("img-2", "/launch/two.png", "two bytes"),
	}
	control.Submit("keep [img-1] and [img-2]", images)
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runPhaseOnDriver: %v", err)
		}
	case <-time.After(phaseDriverTestTimeout):
		t.Fatal("phase did not finish")
	}

	if got := runs.Load(); got != 1 {
		t.Fatalf("runs = %d, want only the phase prompt because no steer was delivered", got)
	}
	if len(store.imported) != 1 {
		t.Fatalf("successful imports = %v, want one before the simulated failure", store.imported)
	}
	if len(store.removed) != 1 || store.removed[0] != store.imported[0] {
		t.Fatalf("removed = %v, want the copied image %s rolled back", store.removed, store.imported[0])
	}
	if all := store.All(); len(all) != 0 {
		t.Fatalf("store = %+v, want the partial import rolled back", all)
	}
	if images[0].ID != "img-1" || images[1].ID != "img-2" || images[0].FilePath != "/launch/one.png" {
		t.Fatalf("source images = %+v, want the interactive references unchanged", images)
	}
	select {
	case warning := <-warnings:
		if !strings.Contains(warning, "not delivered") || !strings.Contains(warning, "img-2") {
			t.Fatalf("warning = %q, want an undelivered steer naming img-2", warning)
		}
	default:
		t.Fatal("no warning emitted for the rolled-back steer")
	}
}

func TestPhaseDriverDeliversGoodSteerFromMixedBatch(t *testing.T) {
	t.Parallel()
	badImageSteer := func() agent.SteerMessage {
		return agent.SteerMessage{
			Text:   "bad [img-9]",
			Images: []agent.ImageBlock{{ID: "img-9", FilePath: "/launch/missing.png", MediaType: "image/png"}},
		}
	}
	tests := []struct {
		name        string
		queued      []agent.SteerMessage
		wantContent string
		wantImages  int
		wantStore   int
	}{
		{
			name: "bad image and good image",
			queued: []agent.SteerMessage{
				badImageSteer(),
				{Text: "good [img-1]", Images: []agent.ImageBlock{pastedImage("img-1", "/launch/good.png", "good bytes")}},
			},
			wantContent: "good [img-1]",
			wantImages:  1,
			wantStore:   1,
		},
		{
			name:        "text-only and bad image",
			queued:      []agent.SteerMessage{{Text: "plain text"}, badImageSteer()},
			wantContent: "plain text\n\nbad [img-9]",
			wantImages:  0,
			wantStore:   0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := agent.NewImageStore(t.TempDir())
			queue := agent.NewSteerQueue()
			for _, msg := range tt.queued {
				queue.Add(msg)
			}

			h := &phaseHarness{bg: &phaseBackground{}}
			delivered := make(chan agent.Message, 1)
			host := h.host(func(_ context.Context, in agent.DriverRunInput) (agent.DriverRunOutput, error) {
				delivered <- in.Conversation[len(in.Conversation)-1]
				return agent.DriverRunOutput{Conversation: assistantReply("done", in.Conversation)}, nil
			})
			host.images = store
			host.steers = queue
			warnings := make(chan string, 4)
			host.events = output.SinkFunc(func(event output.Event) {
				if payload, ok := event.Payload.(output.ConversationWarningEvent); ok {
					warnings <- payload.Message
				}
			})

			if _, err := runPhaseOnDriver(context.Background(), h.input(), host); err != nil {
				t.Fatalf("runPhaseOnDriver: %v", err)
			}
			msg := <-delivered
			if !strings.Contains(msg.Content, tt.wantContent) {
				t.Fatalf("delivered content = %q, want it to carry %q", msg.Content, tt.wantContent)
			}
			if len(msg.Images) != tt.wantImages {
				t.Fatalf("delivered images = %+v, want %d", msg.Images, tt.wantImages)
			}
			if got := len(store.All()); got != tt.wantStore {
				t.Fatalf("store images = %d, want %d", got, tt.wantStore)
			}
			select {
			case warning := <-warnings:
				if !strings.Contains(warning, "not delivered") || !strings.Contains(warning, "img-9") {
					t.Fatalf("warning = %q, want an undelivered steer naming img-9", warning)
				}
			default:
				t.Fatal("no warning emitted for the bad image steer")
			}
			select {
			case warning := <-warnings:
				t.Fatalf("unexpected extra warning: %q", warning)
			default:
			}
		})
	}
}

func TestPhaseControlWarningsStayVisibleAfterStopError(t *testing.T) {
	t.Parallel()
	var got []output.ConversationWarningEvent
	c := &phaseControl{events: output.SinkFunc(func(event output.Event) {
		if payload, ok := event.Payload.(output.ConversationWarningEvent); ok {
			got = append(got, payload)
		}
	})}

	c.warn(phaseSteerClosedWarning)

	if len(got) != 1 || got[0].Message != phaseSteerClosedWarning {
		t.Fatalf("warnings = %+v, want %q", got, phaseSteerClosedWarning)
	}
	if got[0].Kind == output.ConversationWarningKindRun {
		t.Fatal("warning uses the run kind, which the TUI suppresses after a stop error")
	}
}

func assertImportedImage(t *testing.T, store *agent.ImageStore, images []agent.ImageBlock, want string) {
	t.Helper()
	if len(images) != 1 {
		t.Fatalf("images = %+v, want one block", images)
	}
	ref, ok := store.Get(images[0].ID)
	if !ok {
		t.Fatalf("image %q absent from the receiving store", images[0].ID)
	}
	data, err := os.ReadFile(ref.FilePath)
	if err != nil || string(data) != want {
		t.Fatalf("stored bytes = %q, err = %v, want %q", data, err, want)
	}
}
