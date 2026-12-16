package interactive

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
)

// TestRunPhaseOnDriverResultCarriesLastMainRequest proves the phase result
// returns the driver's last main request on success and on failure. A phase
// that fails before any main call returns none.
func TestRunPhaseOnDriverResultCarriesLastMainRequest(t *testing.T) {
	req := agent.LastMainRequest{At: time.Unix(200, 0), ProviderAlias: "openai", BackendModelID: "gpt-test", PromptCacheKey: "cache-key"}
	boom := errors.New("provider down")
	tests := []struct {
		name    string
		out     agent.LastMainRequest
		err     error
		want    agent.LastMainRequest
		wantErr bool
	}{
		{name: "success returns the run's request", out: req, want: req},
		{name: "failure after a main call returns that request", out: req, err: boom, want: req, wantErr: true},
		{name: "early failure returns no request", err: boom, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &phaseHarness{bg: &phaseBackground{}}
			host := h.host(func(_ context.Context, in agent.DriverRunInput) (agent.DriverRunOutput, error) {
				return agent.DriverRunOutput{Conversation: in.Conversation, LastMainRequest: tt.out}, tt.err
			})

			result, err := RunPhaseOnDriver(context.Background(), h.input(), host)
			if (err != nil) != tt.wantErr {
				t.Fatalf("RunPhaseOnDriver() error = %v, want error = %v", err, tt.wantErr)
			}
			if result.LastMainRequest != tt.want {
				t.Errorf("RunResult.LastMainRequest = %+v, want %+v", result.LastMainRequest, tt.want)
			}
		})
	}
}
