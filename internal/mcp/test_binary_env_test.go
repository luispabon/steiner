package mcp

// Environment markers that select a purpose for a re-exec'd copy of this test
// binary. TestMain must recognize intentional helper children before it rejects
// an unmarked copy as a fixture re-entry.
const (
	// fixtureWrapperChildEnv marks TestFixtureWrapper's deliberately unmarked
	// re-entry child.
	fixtureWrapperChildEnv = "STEINER_MCP_FIXTURE_WRAPPER_CHILD"

	// treeHelperEnv selects the Windows process-tree re-exec helpers.
	treeHelperEnv = "STEINER_MCP_TREE_HELPER"

	// fixtureParentEnv marks a test binary that runs the suite; a copy that
	// inherits it and starts in test mode lacks the fixture marker.
	fixtureParentEnv = "STEINER_MCP_FIXTURE_PARENT"
)
