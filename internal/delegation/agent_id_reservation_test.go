package delegation

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
)

// TestReserveAgentID verifies the reserver mints fresh IDs in call order from
// its supervisor's sequence for the spawning sub_agent tool, and reserves
// nothing for follow_up, which resumes an existing agent under its original ID.
func TestReserveAgentID(t *testing.T) {
	t.Parallel()
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})

	if got := s.ReserveAgentID(SubAgentToolName); got != "child-1" {
		t.Fatalf("first reserve = %q, want child-1", got)
	}
	if got := s.ReserveAgentID(SubAgentToolName); got != "child-2" {
		t.Fatalf("second reserve = %q, want child-2", got)
	}
	if got := s.ReserveAgentID(FollowUpToolName); got != "" {
		t.Fatalf("follow_up reserve = %q, want empty", got)
	}
}

// TestReserveAgentIDIsPerSupervisor verifies a replacement runtime reserves
// child-1 itself instead of continuing the previous runtime's numbering, and
// that the two sequences never mix afterwards.
func TestReserveAgentIDIsPerSupervisor(t *testing.T) {
	t.Parallel()
	first := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	if got := first.ReserveAgentID(SubAgentToolName); got != "child-1" {
		t.Fatalf("first supervisor reserve = %q, want child-1", got)
	}

	second := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	if got := second.ReserveAgentID(SubAgentToolName); got != "child-1" {
		t.Fatalf("second supervisor reserve = %q, want child-1", got)
	}
	if got := second.ReserveAgentID(SubAgentToolName); got != "child-2" {
		t.Fatalf("second supervisor second reserve = %q, want child-2", got)
	}
	if got := first.ReserveAgentID(SubAgentToolName); got != "child-2" {
		t.Fatalf("first supervisor second reserve = %q, want child-2", got)
	}
}

// TestReserveAgentIDExhaustion verifies a saturated sequence reserves nothing
// and never wraps back to an earlier child ID.
func TestReserveAgentIDExhaustion(t *testing.T) {
	t.Parallel()
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	setAgentSeqForTesting(t, s, math.MaxUint64)

	if got := s.ReserveAgentID(SubAgentToolName); got != "" {
		t.Fatalf("reserve at exhaustion = %q, want empty", got)
	}
	if got := s.agentSeq; got != math.MaxUint64 {
		t.Fatalf("sequence = %d after failed reserve, want %d", got, uint64(math.MaxUint64))
	}
}

// TestSpecializedHandlerUsesReservedAgentID verifies a specialized child binds
// to the child ID reserved on its context, and falls back to minting one from
// the handler's own supervisor when the context carries no reservation.
func TestSpecializedHandlerUsesReservedAgentID(t *testing.T) {
	t.Run("reserved", func(t *testing.T) {
		var captured string
		deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			captured = req.AgentID
			return successRunState(), nil
		}})
		ctx := agent.WithDelegationAgentID(context.Background(), "child-42")
		if _, err := newSpecializedHandler(AgentTypeExplore, deps)(ctx, validStructuredTask("explore")); err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		if captured != "child-42" {
			t.Fatalf("AgentID = %q, want child-42", captured)
		}
	})
	t.Run("fallback", func(t *testing.T) {
		var captured string
		deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			captured = req.AgentID
			return successRunState(), nil
		}})
		deps.Supervisor = NewSupervisor(SupervisorOptions{MaxParallel: 1})
		if _, err := newSpecializedHandler(AgentTypeExplore, deps)(context.Background(), validStructuredTask("explore")); err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		if captured != "child-1" {
			t.Fatalf("AgentID = %q, want child-1 from the handler's supervisor sequence", captured)
		}
	})
}

// TestHandlerIDExhaustionFailsBeforeDispatch verifies both spawning handlers
// fail closed through SetupError, projecting a clear exhaustion reason, when the
// handler's supervisor cannot mint a child ID. No runner runs, so no child is
// dispatched.
func TestHandlerIDExhaustionFailsBeforeDispatch(t *testing.T) {
	t.Parallel()

	t.Run("specialized", func(t *testing.T) {
		dispatched := false
		deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
			dispatched = true
			return successRunState(), nil
		}})
		deps.Supervisor = exhaustedSupervisorForTesting(t)
		_, err := newSpecializedHandler(AgentTypeExplore, deps)(context.Background(), validStructuredTask("explore"))
		assertIDExhaustedSetupError(t, err)
		if dispatched {
			t.Fatal("runner dispatched despite exhausted agent ID space")
		}
	})

	t.Run("vision", func(t *testing.T) {
		dir := t.TempDir()
		imgPath := filepath.Join(dir, "test.png")
		if err := os.WriteFile(imgPath, []byte("fake-png-content"), 0o600); err != nil {
			t.Fatalf("write temp image: %v", err)
		}
		store := agent.NewImageStore(dir)
		ref := store.Register(imgPath, "image/png", 10, 20, 15)

		dispatched := false
		deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
			dispatched = true
			return successRunState(), nil
		}})
		deps.ImageStore = store
		deps.CacheKeyStore = NewCacheKeyStore()
		deps.Supervisor = exhaustedSupervisorForTesting(t)
		input := map[string]any{
			"objective":        "describe image",
			"context":          "background",
			"deliverable":      "description",
			"constraints":      []any{},
			"success_criteria": []any{},
			"checks":           []any{},
			"image_id":         ref.ID,
		}
		_, err := newVisionHandler(deps)(context.Background(), input)
		assertIDExhaustedSetupError(t, err)
		if dispatched {
			t.Fatal("vision runner dispatched despite exhausted agent ID space")
		}
	})
}

// exhaustedSupervisorForTesting returns a supervisor whose child ID sequence
// is spent, so the next fallback mint fails.
func exhaustedSupervisorForTesting(t *testing.T) *Supervisor {
	t.Helper()
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	setAgentSeqForTesting(t, s, math.MaxUint64)
	return s
}

func assertIDExhaustedSetupError(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, errAgentIDExhausted) {
		t.Fatalf("handler error = %v, want errAgentIDExhausted", err)
	}
	var setupErr *SetupError
	if !errors.As(err, &setupErr) {
		t.Fatalf("handler error type = %T, want *SetupError", err)
	}
	if reason := setupErr.ProjectToolError().Reason; !strings.Contains(reason, "exhausted") {
		t.Fatalf("projected reason = %q, want it to name exhaustion", reason)
	}
}

// TestVisionHandlerUsesReservedAgentID is the vision analogue: the vision child
// binds to the child ID reserved on its context rather than minting a new one.
func TestVisionHandlerUsesReservedAgentID(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "test.png")
	if err := os.WriteFile(imgPath, []byte("fake-png-content"), 0o600); err != nil {
		t.Fatalf("write temp image: %v", err)
	}
	store := agent.NewImageStore(dir)
	ref := store.Register(imgPath, "image/png", 10, 20, 15)

	var captured string
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		captured = req.AgentID
		return successRunState(), nil
	}})
	deps.ImageStore = store
	deps.CacheKeyStore = NewCacheKeyStore()

	input := map[string]any{
		"objective":        "describe image",
		"context":          "background",
		"deliverable":      "description",
		"constraints":      []any{},
		"success_criteria": []any{},
		"checks":           []any{},
		"image_id":         ref.ID,
	}
	ctx := agent.WithDelegationAgentID(context.Background(), "child-9")
	if _, err := newVisionHandler(deps)(ctx, input); err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if captured != "child-9" {
		t.Fatalf("AgentID = %q, want child-9", captured)
	}
}
