package sandbox

import (
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

func TestScopeWritesTo_DisabledSandboxFails(t *testing.T) {
	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, "/workspace", "/workspace", "", "")
	if err := s.ScopeWritesTo(WriteScope{}); err == nil {
		t.Fatal("disabled sandbox accepted scoped writes")
	}
}
