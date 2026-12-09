package fixtureserver

// Env is the environment variable that makes a test binary act as the fixture
// server (by calling Main from its TestMain) instead of running tests.
const Env = "STEINER_MCP_FIXTURE_SERVER"
