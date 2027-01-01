package config

// ExecutionMode defines the execution mode for plan or build behavior.
type ExecutionMode string

const (
	// ExecutionModePlan sets execution mode to plan.
	ExecutionModePlan ExecutionMode = "plan"
	// ExecutionModeBuild sets execution mode to build.
	ExecutionModeBuild ExecutionMode = "build"
)

// PlanModeWritableDirs returns the project-relative directories that stay
// writable in plan mode. It is the single source of truth for tool policy, the
// plan-mode denial message, sandbox mounts, and the best-effort directory
// creation performed before sandboxed commands run. A fresh slice is returned
// on each call so callers cannot mutate the shared list.
func PlanModeWritableDirs() []string {
	return []string{".steiner/plans", ".steiner/security"}
}

// OrchestrationLevel controls how strongly the system preamble steers the
// orchestrator towards sub-agent delegation.
type OrchestrationLevel string

const (
	// OrchestrationLevelStandard renders the full delegation canon.
	OrchestrationLevelStandard OrchestrationLevel = "standard"
	// OrchestrationLevelLow omits the delegation exhortation sections.
	OrchestrationLevelLow OrchestrationLevel = "low"
)

// ModesConfig holds execution mode configuration.
type ModesConfig struct {
	Default ExecutionMode `yaml:"default"`
}

// ContextManagementConfig holds baseline context management settings.
type ContextManagementConfig struct {
	ReadAnnotations    bool                      `yaml:"read_annotations"`
	CompactionSegments SegmentedCompactionPolicy `yaml:"compaction_segments"`
}

// ProviderType is the type of model provider.
type ProviderType string

const (
	// ProviderTypeOpenAICompat targets OpenAI-compatible HTTP APIs.
	ProviderTypeOpenAICompat ProviderType = "openai_compat"
	// ProviderTypeOllama targets the Ollama API.
	ProviderTypeOllama ProviderType = "ollama"
	// ProviderTypeLMStudio targets LM Studio's OpenAI-compatible API.
	ProviderTypeLMStudio ProviderType = "lmstudio"
	// ProviderTypeOpenRouter targets the OpenRouter API.
	ProviderTypeOpenRouter ProviderType = "openrouter"
	// ProviderTypeOpenAI targets the native OpenAI API.
	ProviderTypeOpenAI ProviderType = "openai"
	// ProviderTypeAnthropic targets the native Anthropic API.
	ProviderTypeAnthropic ProviderType = "anthropic"
	// ProviderTypeGemini targets the native Gemini API.
	ProviderTypeGemini ProviderType = "gemini"
	// ProviderTypeLiteLLM targets a LiteLLM gateway endpoint.
	ProviderTypeLiteLLM ProviderType = "litellm"
	// ProviderTypeCodex targets the OpenAI Codex API via OAuth.
	ProviderTypeCodex ProviderType = "codex"
	// ProviderTypeOpencodeGo targets the OpenCode Go API.
	ProviderTypeOpencodeGo ProviderType = "opencode_go"
	// ProviderTypeOpencodeZen targets the OpenCode Zen API.
	ProviderTypeOpencodeZen ProviderType = "opencode_zen"
	// ProviderTypeMistral targets Mistral La Plateforme's OpenAI-compatible API.
	ProviderTypeMistral ProviderType = "mistral"
	// ProviderTypeClaudeSubscription drives the user's signed-in claude CLI on their Claude subscription.
	ProviderTypeClaudeSubscription ProviderType = "claude_subscription"
)

// allProviderTypes is the set of supported provider type constants used by
// ProviderType.Valid.
var allProviderTypes = []ProviderType{
	ProviderTypeOpenAICompat,
	ProviderTypeOllama,
	ProviderTypeLMStudio,
	ProviderTypeOpenRouter,
	ProviderTypeOpenAI,
	ProviderTypeAnthropic,
	ProviderTypeGemini,
	ProviderTypeLiteLLM,
	ProviderTypeCodex,
	ProviderTypeOpencodeGo,
	ProviderTypeOpencodeZen,
	ProviderTypeMistral,
	ProviderTypeClaudeSubscription,
}

// Valid reports whether t is a supported provider type.
func (t ProviderType) Valid() bool {
	for _, candidate := range allProviderTypes {
		if t == candidate {
			return true
		}
	}
	return false
}

// CodexConfig configures Codex OAuth provider-specific behavior.
type CodexConfig struct {
	MinRequestInterval Duration `yaml:"min_request_interval"`
}

// ProviderConfig configures a model provider.
type ProviderConfig struct {
	Type                    ProviderType      `yaml:"type"`
	BaseURL                 string            `yaml:"base_url"`
	APIKey                  string            `yaml:"api_key"`
	APIKeyEnv               string            `yaml:"api_key_env"`
	Headers                 map[string]string `yaml:"headers"`
	Timeout                 Duration          `yaml:"timeout"`
	CompactionFallbackAfter Duration          `yaml:"compaction_fallback_after"`
	PromptCacheTTL          Duration          `yaml:"prompt_cache_ttl"`
	Codex                   CodexConfig       `yaml:"codex"`
}

// AdvancedLimitsConfig defines token limits for model inference.
type AdvancedLimitsConfig struct {
	ContextWindow             int `yaml:"context_window"`
	MaxOutputTokens           int `yaml:"max_output_tokens"`
	CompactionThresholdTokens int `yaml:"compaction_threshold_tokens"`
	contextWindowSet          bool
	compactionThresholdSet    bool
}

// ContextWindowExplicit reports whether context_window should override metadata.
func (l AdvancedLimitsConfig) ContextWindowExplicit() bool {
	return l.contextWindowSet || l.ContextWindow > 0 && l.ContextWindow != 32768
}

// ContextWindowProvenance returns stable input for resolver fingerprints.
func (l AdvancedLimitsConfig) ContextWindowProvenance() string {
	if l.contextWindowSet {
		return "explicit"
	}
	return "inherited"
}

// CompactionThresholdTokensExplicit reports whether compaction_threshold_tokens
// was explicitly configured.
func (l AdvancedLimitsConfig) CompactionThresholdTokensExplicit() bool {
	return l.compactionThresholdSet || l.CompactionThresholdTokens != 0
}

// ModelTransportType controls how Steiner chooses the request transport for a model.
type ModelTransportType string

const (
	// ModelTransportAuto uses models.dev metadata when available, else the configured provider type.
	ModelTransportAuto ModelTransportType = "auto"
	// ModelTransportOpenAICompat forces OpenAI-compatible request transport.
	ModelTransportOpenAICompat ModelTransportType = "openai_compat"
	// ModelTransportAnthropic forces Anthropic-native request transport.
	ModelTransportAnthropic ModelTransportType = "anthropic"
)

// AdvancedConfig holds advanced model-specific configuration.
type AdvancedConfig struct {
	Limits            AdvancedLimitsConfig `yaml:"limits"`
	ReasoningEchoBack *bool                `yaml:"reasoning_echo_back"`
	Transport         ModelTransportType   `yaml:"transport"`
	Reasoning         ReasoningConfig      `yaml:"reasoning"`
	Codex             ModelCodexConfig     `yaml:"codex"`
}

// ModelCodexConfig configures Codex-specific model behavior.
type ModelCodexConfig struct {
	UseMaxContextWindow bool `yaml:"use_max_context_window"`
}

// ReasoningConfig configures model reasoning effort. Values are
// provider/model-native strings (e.g. "low", "high", "xhigh") and are not
// normalized into a Steiner-owned enum.
type ReasoningConfig struct {
	Effort           string   `yaml:"effort"`
	SupportedEfforts []string `yaml:"supported_efforts"`
}

// SearchConfig configures web search integration.
type SearchConfig struct {
	Backend     string `yaml:"backend"`
	SearxngURL  string `yaml:"searxng_url"`
	KagiAPIKey  string `yaml:"kagi_api_key"`
	BraveAPIKey string `yaml:"brave_api_key"`
}

// MCPConfig configures Model Context Protocol servers.
type MCPConfig struct {
	Enabled bool                       `yaml:"enabled"`
	Servers map[string]MCPServerConfig `yaml:"servers"`
}

// MCPServerConfig declares one MCP server.
type MCPServerConfig struct {
	Enabled          bool              `yaml:"enabled"`
	Transport        string            `yaml:"transport"`
	Command          string            `yaml:"command"`
	Args             []string          `yaml:"args"`
	Env              map[string]string `yaml:"env"`
	URL              string            `yaml:"url"`
	Headers          map[string]string `yaml:"headers"`
	Approval         string            `yaml:"approval"`
	TrustAnnotations bool              `yaml:"trust_annotations"`
	ConnectTimeout   Duration          `yaml:"connect_timeout"`
	AllowedTools     []string          `yaml:"allowed_tools"`
	BlockedTools     []string          `yaml:"blocked_tools"`
	SubAgents        []string          `yaml:"sub_agents"`
}

// LSPConfig configures optional LSP-backed code intelligence.
type LSPConfig struct {
	Enabled           bool                       `yaml:"enabled"`
	IdleTimeout       Duration                   `yaml:"idle_timeout"`
	RequestTimeout    Duration                   `yaml:"request_timeout"`
	ReadyTimeout      Duration                   `yaml:"ready_timeout"`
	ReadyGracePeriod  Duration                   `yaml:"ready_grace_period"`
	DiagnosticsWindow Duration                   `yaml:"diagnostics_window"`
	MaxResults        int                        `yaml:"max_results"`
	CacheDir          string                     `yaml:"cache_dir"`
	Servers           map[string]LSPServerConfig `yaml:"servers"`
}

// LSPServerConfig declares one language server.
type LSPServerConfig struct {
	Enabled               bool              `yaml:"enabled"`
	Command               string            `yaml:"command"`
	Args                  []string          `yaml:"args"`
	Env                   map[string]string `yaml:"env"`
	FileExtensions        []string          `yaml:"file_extensions"`
	RootMarkers           []string          `yaml:"root_markers"`
	InitializationOptions map[string]any    `yaml:"initialization_options"`
}

// SandboxConfig controls bubblewrap sandbox behaviour for tool execution.
type SandboxConfig struct {
	Enabled                      bool        `yaml:"enabled"`
	WarningOnUnsupportedPlatform bool        `yaml:"warning_on_unsupported_platform"`
	EnvPassthrough               []string    `yaml:"env_passthrough"`
	EnvPassthroughAll            bool        `yaml:"env_passthrough_all"`
	BindHostCache                bool        `yaml:"bind_host_cache"`
	GoTrimpath                   bool        `yaml:"go_trimpath"`
	HostMounts                   []HostMount `yaml:"host_mounts"`
	// WindowsLauncherPath locates the MXC launcher for the Windows sandbox.
	// It only selects a file to verify: the located launcher must still match
	// the pinned size, SHA-256 and signature. Empty means the embedded
	// launcher, then wxc-exec.exe beside the executable. Ignored off Windows.
	WindowsLauncherPath string `yaml:"windows_launcher_path"`

	// DisabledBy names the layer that last set Enabled=false: one of the
	// SandboxDisabledBy* constants, or "" when the sandbox is enabled.
	DisabledBy string `yaml:"-"`
}

const (
	// SandboxDisabledByGlobalConfig marks the sandbox as disabled by the global config layer.
	SandboxDisabledByGlobalConfig = "global_config"
	// SandboxDisabledByProjectConfig marks the sandbox as disabled by the project config layer.
	SandboxDisabledByProjectConfig = "project_config"
	// SandboxDisabledByCLIUnsafe marks the sandbox as disabled by the --unsafe CLI flag.
	SandboxDisabledByCLIUnsafe = "cli_unsafe"
	// SandboxDisabledByCLISet marks the sandbox as disabled by a --set CLI assignment.
	SandboxDisabledByCLISet = "cli_set"
)

// PermissionsConfig holds host-capability flags granted to the sandbox.
type PermissionsConfig struct {
	Docker bool `yaml:"docker"`
}

// HostMount describes an additional host path mounted inside the sandbox.
type HostMount struct {
	Path string `yaml:"path"`
	Mode string `yaml:"mode"` // "ro" or "rw"
}

// ShellConfig configures the shell that runs bash tool commands.
type ShellConfig struct {
	// BashPath is the absolute path to the bash executable. Empty means the
	// platform default: /bin/bash on Unix, Git Bash discovery on Windows.
	BashPath string `yaml:"bash_path"`
}

// Config is the complete application configuration.
type Config struct {
	Providers            map[string]ProviderConfig  `yaml:"providers"`
	Models               ModelsConfig               `yaml:"models"`
	Limits               LimitsConfig               `yaml:"limits"`
	Sandbox              SandboxConfig              `yaml:"sandbox"`
	Permissions          PermissionsConfig          `yaml:"permissions"`
	SubAgent             SubAgentConfig             `yaml:"sub_agent"`
	Advisor              AdvisorConfig              `yaml:"advisor"`
	OneShot              oneshotConfig              `yaml:"oneshot"`
	DesktopNotifications desktopNotificationsConfig `yaml:"desktop_notifications"`
	UpdateCheck          UpdateCheckConfig          `yaml:"update_check"`
	Tools                map[string]ToolConfig      `yaml:"tools"`
	ProjectContext       ProjectContextConfig       `yaml:"project_context"`
	Paths                PathsConfig                `yaml:"paths"`
	Logging              LoggingConfig              `yaml:"logging"`
	Diagnostics          DiagnosticsConfig          `yaml:"diagnostics"`
	ContextManagement    ContextManagementConfig    `yaml:"context_management"`
	Search               SearchConfig               `yaml:"search"`
	MCP                  MCPConfig                  `yaml:"mcp"`
	LSP                  LSPConfig                  `yaml:"lsp"`
	Modes                ModesConfig                `yaml:"modes"`
	Shell                ShellConfig                `yaml:"shell"`
	TUI                  TUIConfig                  `yaml:"tui"`
	Selection            SelectionConfig            `yaml:"-"`
}

// TUIConfig configures the interactive terminal UI.
type TUIConfig struct {
	// FPS is the renderer frame rate. Bubble Tea flushes the terminal on this
	// ticker, so it bounds how long a processed keystroke waits before it is
	// visible: the average wait is half a frame. Raising it reduces that wait
	// and increases CPU proportionally, because renderer flush dominates TUI
	// CPU cost. Valid range 1-120; Bubble Tea caps above 120.
	FPS int `yaml:"fps"`
	// QuotaRefreshInterval is the snapshot age after which a finished run
	// refetches used subscription accounts in the TUI. Zero disables that
	// refresh; negative values are rejected.
	QuotaRefreshInterval Duration `yaml:"quota_refresh_interval"`
}

// ModelProfile contains model assignments for one execution profile. Profiles
// are independent: each must set default_model, and omitted role assignments
// fall back to that profile's own default_model. Profiles never inherit from
// one another.
type ModelProfile struct {
	DefaultModel       string            `yaml:"default_model"`
	Advisor            string            `yaml:"advisor"`
	CompactionFallback string            `yaml:"compaction_fallback"`
	SubAgents          map[string]string `yaml:"sub_agents"`
	OneShot            map[string]string `yaml:"oneshot"`
	WorkflowHandoff    map[string]string `yaml:"workflow_handoff"`
}

// EffectiveModelAssignments contains resolved assignments for one profile.
type EffectiveModelAssignments struct {
	ProfileName             string
	DefaultModel            string
	Advisor                 string
	CompactionFallback      string
	SubAgents               map[string]string
	OneShot                 map[string]string
	WorkflowHandoff         map[string]string
	ActiveOrchestratorModel string
}

// ModelsConfig consolidates model definitions and named profile assignments.
type ModelsConfig struct {
	Definitions      map[string]ModelConfig    `yaml:"definitions"`
	DiscoveryEnabled bool                      `yaml:"discovery_enabled"`
	Profiles         map[string]ModelProfile   `yaml:"profiles"`
	Effective        EffectiveModelAssignments `yaml:"-"`
}

// ModelConfig configures a model instance.
type ModelConfig struct {
	Provider     string         `yaml:"provider"`
	ID           string         `yaml:"id"`
	Params       map[string]any `yaml:"params"`
	ExtraParams  map[string]any `yaml:"extra_params"`
	PromptSuffix string         `yaml:"prompt_suffix"`
	Retry        RetryConfig    `yaml:"retry"`
	Prompts      ModelPrompts   `yaml:"prompts"`
	Advanced     AdvancedConfig `yaml:"advanced"`
	Vision       *bool          `yaml:"vision"`
}

// RetryConfig controls retry behaviour for model requests.
type RetryConfig struct {
	Enabled        bool     `yaml:"enabled"`
	MaxAttempts    int      `yaml:"max_attempts"`
	InitialBackoff Duration `yaml:"initial_backoff"`
	MaxBackoff     Duration `yaml:"max_backoff"`
	RetryAfterMax  Duration `yaml:"retry_after_max"`
}

// ModelPrompts contains per-model prompt overrides. These override the
// embedded default prompts and are only settable via config file.
type ModelPrompts struct {
	System       string `yaml:"system"`
	Compaction   string `yaml:"compaction"`
	SystemSuffix string `yaml:"system_suffix,omitempty"`
}

// LimitsConfig defines runtime limits for turns, tokens, and tools.
type LimitsConfig struct {
	MaxTurns           int                 `yaml:"max_turns"`
	MaxTokens          int                 `yaml:"max_tokens"`
	ModelCallTimeout   Duration            `yaml:"model_call_timeout"`
	ToolTimeoutDefault Duration            `yaml:"tool_timeout_default"`
	ToolTimeouts       map[string]Duration `yaml:"tool_timeouts"`
	ToolOutputMaxBytes int                 `yaml:"tool_output_max_bytes"`
	// MaxParallelTools bounds how many parallel-safe tool calls run concurrently within one turn.
	MaxParallelTools int `yaml:"max_parallel_tools"`
}

const (
	// MinSubAgentMaxTurns is the minimum allowed turn budget for an enabled sub-agent.
	MinSubAgentMaxTurns = 15
	// DefaultSubAgentMaxTokens is the fallback token budget for a sub-agent.
	DefaultSubAgentMaxTokens = 400000
	// minAdvisorContextReductionThresholdTokens is the smallest non-zero
	// advisor.context_reduction_threshold_tokens value accepted. Lower non-zero
	// values trigger reduction too eagerly; 0 disables reduction.
	minAdvisorContextReductionThresholdTokens = 48000
)

// SubAgentConfig controls delegated child-agent execution limits.
type SubAgentConfig struct {
	Enabled   bool `yaml:"enabled"`
	MaxTurns  int  `yaml:"max_turns"`
	MaxTokens int  `yaml:"max_tokens"`
	// MaxParallel is the session-wide cap on concurrently running delegated
	// children (specialized sub-agent spawns, follow_up). Further spawns queue
	// FIFO; more than 2x MaxParallel outstanding (running plus queued) is a tool
	// error. Distinct
	// from limits.max_parallel_tools, which bounds ordinary parallel-safe tool
	// calls (read, glob, grep, fetch_url, web_search) in the same turn; see
	// internal/agent.ParallelClass.
	MaxParallel int `yaml:"max_parallel"`
	// MaxFollowUps caps how many times a single delegated child may be resumed
	// via follow_up. Each resume extends the child's turn budget cumulatively
	// (see delegation.buildContinuationRequest), so this bounds the worst-case
	// accumulated per-child turn allowance as well as resume count itself.
	MaxFollowUps int `yaml:"max_follow_ups"`
	// OrchestrationLevel is the startup orchestration level; ignored when Enabled is false.
	OrchestrationLevel OrchestrationLevel `yaml:"orchestration_level"`
}

// Valid reports whether l is one of the recognised orchestration levels.
func (l OrchestrationLevel) Valid() bool {
	switch l {
	case OrchestrationLevelStandard, OrchestrationLevelLow:
		return true
	default:
		return false
	}
}

// AdvisorConfig controls the optional advisor reasoning pass.
type AdvisorConfig struct {
	Enabled            bool      `yaml:"enabled"`
	MaxUsesPerRun      int       `yaml:"max_uses_per_run"`
	MaxUsesPerSubAgent int       `yaml:"max_uses_per_sub_agent"`
	MaxTokens          *int      `yaml:"max_tokens"`
	Timeout            *Duration `yaml:"timeout"`
	// ContextReductionThresholdTokens is the soft input-token threshold above which the
	// advisor trims older ordinary tool output from its request. 0 disables
	// reduction; any other value must be at least
	// minAdvisorContextReductionThresholdTokens. The advisor model's context
	// window can lower the effective trigger below the configured value.
	ContextReductionThresholdTokens int `yaml:"context_reduction_threshold_tokens"`
}

type oneshotConfig struct {
	AutoPR bool `yaml:"auto_pr"`
}

type desktopNotificationsConfig struct {
	Enabled  bool `yaml:"enabled"`
	Duration int  `yaml:"duration"`
}

// UpdateCheckConfig configures the passive startup version-upgrade check.
type UpdateCheckConfig struct {
	Enabled       bool `yaml:"enabled"`
	IntervalHours int  `yaml:"interval_hours"`
}

// ToolConfig defines an externally configured tool.
type ToolConfig struct {
	Exec        string         `yaml:"exec"`
	Subcommand  string         `yaml:"subcommand"`
	Description string         `yaml:"description"`
	Parameters  map[string]any `yaml:"parameters"`
	Timeout     Duration       `yaml:"timeout"`
}

// ProjectContextConfig defines extra project files included in prompts.
type ProjectContextConfig struct {
	// MaxBytes is the byte budget for extra project context files.
	MaxBytes int `yaml:"max_bytes"`
	// MaxTokens is deprecated; use MaxBytes. When set and MaxBytes is unset,
	// it is converted to bytes as MaxTokens * 4 at load time.
	MaxTokens   int      `yaml:"max_tokens,omitempty"`
	ExtraFiles  []string `yaml:"extra_files"`
	IgnoreFiles []string `yaml:"ignore_files"`
}

// PathsConfig constrains filesystem access for tools.
type PathsConfig struct {
	ProjectRootOnly bool     `yaml:"project_root_only"`
	WritablePaths   []string `yaml:"writable_paths"`
	BlockedPaths    []string `yaml:"blocked_paths"`
	ExcludePaths    []string `yaml:"exclude_paths"`
	ExcludePatterns []string `yaml:"exclude_patterns"`
}

// LoggingConfig controls diagnostic log output.
type LoggingConfig struct {
	Enabled           bool   `yaml:"enabled"`
	Level             string `yaml:"level"`
	File              string `yaml:"file"`
	ThinkingChunk     bool   `yaml:"thinking_chunk"`
	AssistantChunk    bool   `yaml:"assistant_chunk"`
	CompactionLogFile string `yaml:"compaction_log_file"`
}

// DiagnosticsConfig controls structured diagnostics capture. Disabled by default.
type DiagnosticsConfig struct {
	Enabled       bool                     `yaml:"enabled"`
	Dir           string                   `yaml:"dir"`
	RetentionDays int                      `yaml:"retention_days"`
	Streams       DiagnosticsStreamsConfig `yaml:"streams"`
	CaptureBodies bool                     `yaml:"capture_bodies"`
}

// DiagnosticsStreamsConfig gates each diagnostics stream independently; the
// cost per stream differs by orders of magnitude.
type DiagnosticsStreamsConfig struct {
	Cache    bool `yaml:"cache"`
	Provider bool `yaml:"provider"`
	Tool     bool `yaml:"tool"`
	TUI      bool `yaml:"tui"`
	Internal bool `yaml:"internal"`
}
