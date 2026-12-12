package sandbox

// QuietEnv turns off the usage reporting and update checks that common build tools and libraries do on
// their own. It is added to every command a task or a chat runs (sandboxed or not). Nothing here stops a
// download the command itself asks for: these are opt-outs the tools publish, not a network block.
// A task's own environment (ExecSpec.Env) comes later and wins.
var QuietEnv = []string{
	"DO_NOT_TRACK=1", // the shared opt-out many tools honour (consoledonottrack.com)
	// Go: no telemetry upload (the toolchain only counts locally by default; this turns that off too)
	"GOTELEMETRY=off",
	// Python
	"PIP_DISABLE_PIP_VERSION_CHECK=1",
	"HF_HUB_DISABLE_TELEMETRY=1",
	"RAY_USAGE_STATS_ENABLED=0",
	"WANDB_MODE=offline", "WANDB_DISABLED=true",
	"GRADIO_ANALYTICS_ENABLED=False",
	"ANONYMIZED_TELEMETRY=False", // chromadb and others
	"STREAMLIT_BROWSER_GATHER_USAGE_STATS=false",
	"SCARF_NO_ANALYTICS=true", "SCARF_ANALYTICS=false",
	// Node.js
	"NPM_CONFIG_UPDATE_NOTIFIER=false", "NPM_CONFIG_FUND=false", "NO_UPDATE_NOTIFIER=1",
	"NEXT_TELEMETRY_DISABLED=1", "NUXT_TELEMETRY_DISABLED=1", "ASTRO_TELEMETRY_DISABLED=1",
	"GATSBY_TELEMETRY_DISABLED=1", "NG_CLI_ANALYTICS=false", "STORYBOOK_DISABLE_TELEMETRY=1",
	"TURBO_TELEMETRY_DISABLED=1", "YARN_ENABLE_TELEMETRY=0", "ADBLOCK=1", "DISABLE_OPENCOLLECTIVE=1",
	// .NET, PowerShell, others
	"DOTNET_CLI_TELEMETRY_OPTOUT=1", "DOTNET_NOLOGO=1", "POWERSHELL_TELEMETRY_OPTOUT=1",
	"HOMEBREW_NO_ANALYTICS=1", "SAM_CLI_TELEMETRY=0", "AZURE_CORE_COLLECT_TELEMETRY=0",
	"CHECKPOINT_DISABLE=1", // HashiCorp tools' version check
	"OTEL_SDK_DISABLED=true",
}
