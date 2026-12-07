package interactive

import (
	"testing"

	"github.com/luispabon/steiner/internal/agent"
)

func TestMergeRunLineageAdoptsImageRecoveries(t *testing.T) {
	prior := lineageFromMessages([]agent.Message{{Role: agent.MessageRoleUser, Content: "before"}})
	prior.ImageRecoveries = []agent.ImageRecoveryRecord{{ID: "old", Status: agent.ImageRecoveryFailed}}
	run := lineageFromMessages([]agent.Message{{Role: agent.MessageRoleUser, Content: "after"}})
	run.ImageRecoveries = []agent.ImageRecoveryRecord{
		{ID: "old", Status: agent.ImageRecoveryFailed},
		{ID: "new", Status: agent.ImageRecoveryFailed},
	}

	merged := mergeRunLineage(prior, run)

	if len(merged.ImageRecoveries) != 2 || merged.ImageRecoveries[1].ID != "new" {
		t.Fatalf("merged recoveries = %+v, want the run's set", merged.ImageRecoveries)
	}
	merged.ImageRecoveries[1].Status = agent.ImageRecoveryDeliveryUnconfirmed
	if run.ImageRecoveries[1].Status != agent.ImageRecoveryFailed {
		t.Fatal("merge aliased the run's recovery record")
	}
}
