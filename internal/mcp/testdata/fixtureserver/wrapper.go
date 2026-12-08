package fixtureserver

// Env is the environment variable that makes a test binary act as the fixture
// server (by calling Main from its TestMain) instead of running tests.
// WriteWrapper returns the value callers must add to the executed helper's
// environment; the platform-specific files implement it.
const Env = "STEINER_MCP_FIXTURE_SERVER"
