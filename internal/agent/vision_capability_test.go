package agent

import (
	"testing"
)

func TestVisionCapabilities_LatchIncapable(t *testing.T) {
	cap := NewVisionCapabilities(false)

	// First latch should return changed=true
	if changed := cap.LatchIncapable("gpt-4"); !changed {
		t.Errorf("first LatchIncapable returned changed=false, want true")
	}
	if state := cap.Get("gpt-4"); state != VisionIncapable {
		t.Errorf("Get returned %v, want VisionIncapable", state)
	}

	// Second latch should return changed=false
	if changed := cap.LatchIncapable("gpt-4"); changed {
		t.Errorf("second LatchIncapable returned changed=true, want false")
	}
}

func TestVisionCapabilities_SetDerived(t *testing.T) {
	cap := NewVisionCapabilities(false)

	// Set initial capability
	cap.SetDerived("gpt-4", VisionCapable)
	if state := cap.Get("gpt-4"); state != VisionCapable {
		t.Errorf("Get returned %v, want VisionCapable", state)
	}

	// Update Unknown to Capable
	cap2 := NewVisionCapabilities(false)
	cap2.SetDerived("gpt-4", VisionUnknown)
	cap2.SetDerived("gpt-4", VisionCapable)
	if state := cap2.Get("gpt-4"); state != VisionCapable {
		t.Errorf("Get returned %v, want VisionCapable", state)
	}

	// Latch to incapable, then try to overwrite with SetDerived
	cap3 := NewVisionCapabilities(false)
	cap3.LatchIncapable("gpt-4")
	cap3.SetDerived("gpt-4", VisionCapable)
	if state := cap3.Get("gpt-4"); state != VisionIncapable {
		t.Errorf("Get returned %v, want VisionIncapable (latch should prevent override)", state)
	}
}

func TestVisionCapabilities_SnapshotPreservesStateAndSessionSemantics(t *testing.T) {
	shared := NewVisionCapabilities(false)
	shared.SetDerived("known", VisionCapable)
	shared.LatchIncapable("latched")

	snapshot := shared.SnapshotWithSubAgentConfigured(false)
	if snapshot == shared {
		t.Fatal("snapshot shares tracker with session")
	}
	if got := snapshot.Get("known"); got != VisionCapable {
		t.Fatalf("snapshot known state = %v, want VisionCapable", got)
	}
	if got := snapshot.Get("latched"); got != VisionIncapable {
		t.Fatalf("snapshot latched state = %v, want VisionIncapable", got)
	}
	if snapshot.SubAgentConfigured() {
		t.Fatal("snapshot SubAgentConfigured = true, want false (should be frozen at creation time)")
	}

	if !snapshot.TakeNotify("new-alias") {
		t.Fatal("snapshot first notification = false, want true")
	}
	if shared.TakeNotify("new-alias") {
		t.Fatal("shared notification repeated after snapshot notification")
	}

	if !snapshot.LatchIncapable("runtime-latched") {
		t.Fatal("snapshot runtime latch = false, want true")
	}
	if got := shared.Get("runtime-latched"); got != VisionIncapable {
		t.Fatalf("shared runtime-latched state = %v, want VisionIncapable", got)
	}

	shared.SetVisionRoute(true, "")
	if snapshot.SubAgentConfigured() {
		t.Fatal("snapshot configuration changed after shared update, should remain frozen at false")
	}
	later := shared.SnapshotWithSubAgentConfigured(shared.SubAgentConfigured())
	if !later.SubAgentConfigured() {
		t.Fatal("later snapshot did not see shared configuration")
	}
	if got := later.Get("runtime-latched"); got != VisionIncapable {
		t.Fatalf("later snapshot runtime-latched state = %v, want VisionIncapable", got)
	}
}

func TestVisionCapabilities_SnapshotNil(t *testing.T) {
	var capabilities *VisionCapabilities
	if capabilities.SnapshotWithSubAgentConfigured(true) != nil {
		t.Fatal("nil snapshot = non-nil, want nil")
	}
}

func TestVisionCapabilities_TakeNotify(t *testing.T) {
	cap := NewVisionCapabilities(false)

	// First call returns true
	if notified := cap.TakeNotify("gpt-4"); !notified {
		t.Errorf("first TakeNotify returned false, want true")
	}

	// Second call returns false
	if notified := cap.TakeNotify("gpt-4"); notified {
		t.Errorf("second TakeNotify returned true, want false")
	}

	// Different alias returns true
	if notified := cap.TakeNotify("gpt-3.5"); !notified {
		t.Errorf("TakeNotify for different alias returned false, want true")
	}
}

func TestVisionCapabilities_SubAgentConfigured(t *testing.T) {
	cap1 := NewVisionCapabilities(false)
	if cap1.SubAgentConfigured() {
		t.Errorf("SubAgentConfigured returned true, want false")
	}

	cap2 := NewVisionCapabilities(true)
	if !cap2.SubAgentConfigured() {
		t.Errorf("SubAgentConfigured returned false, want true")
	}
	cap2.SetVisionRoute(false, "")
	if cap2.SubAgentConfigured() {
		t.Errorf("SubAgentConfigured returned true after update, want false")
	}
	cap2.SetVisionRoute(true, "")
	if !cap2.SubAgentConfigured() {
		t.Errorf("SubAgentConfigured returned false after update, want true")
	}
}

func TestVisionCapabilities_SetVisionRouteTracksLatch(t *testing.T) {
	cap := NewVisionCapabilities(false)
	cap.SetVisionRoute(true, "route")
	if !cap.SubAgentConfigured() {
		t.Fatal("SubAgentConfigured() = false for an available unknown route, want true")
	}

	cap.LatchIncapable("route")
	if cap.SubAgentConfigured() {
		t.Fatal("SubAgentConfigured() = true after the route latched incapable, want false")
	}

	cap.SetVisionRoute(true, "")
	if !cap.SubAgentConfigured() {
		t.Fatal("SubAgentConfigured() = false after SetVisionRoute(true, \"\") cleared the route alias, want true")
	}
}

func TestVisionCapabilities_SnapshotCopiesRouteAndLatch(t *testing.T) {
	shared := NewVisionCapabilities(false)
	shared.SetVisionRoute(true, "route")

	snapshot := shared.SnapshotWithSubAgentConfigured(shared.SubAgentConfigured())
	if !snapshot.SubAgentConfigured() {
		t.Fatal("snapshot SubAgentConfigured() = false before any latch, want true")
	}

	snapshot.LatchIncapable("route")
	if snapshot.SubAgentConfigured() {
		t.Fatal("snapshot SubAgentConfigured() = true after its route latched, want false")
	}
	if shared.SubAgentConfigured() {
		t.Fatal("shared SubAgentConfigured() = true after a snapshot latch propagated, want false")
	}
}

func TestVisionStateFromPtr(t *testing.T) {
	tests := []struct {
		name     string
		input    *bool
		expected VisionState
	}{
		{
			name:     "nil pointer",
			input:    nil,
			expected: VisionUnknown,
		},
		{
			name:     "false pointer",
			input:    ptrBool(false),
			expected: VisionIncapable,
		},
		{
			name:     "true pointer",
			input:    ptrBool(true),
			expected: VisionCapable,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := VisionStateFromPtr(tt.input)
			if got != tt.expected {
				t.Errorf("VisionStateFromPtr returned %v, want %v", got, tt.expected)
			}
		})
	}
}
