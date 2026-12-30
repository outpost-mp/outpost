package main

import "outpost/internal/llm"

// The Claude and OpenRouter clients live in internal/llm. These aliases keep
// the names the rest of package main already uses; the types are identical,
// so JSON and call sites do not change.

type (
	llmRequest   = llm.Request
	llmResponse  = llm.Response
	llmImage     = llm.Image
	agentTool    = llm.Tool
	toolCall     = llm.ToolCall
	agentMsg     = llm.Msg
	ToolDef      = llm.ToolDef
	WireToolCall = llm.WireToolCall
	orCatalog    = llm.ORCatalog
	editBlock    = llm.EditBlock
)

const (
	imageTokenChars = llm.ImageTokenChars
	charsPerToken   = llm.CharsPerToken
	webSearchUSD    = llm.WebSearchUSD
	webSearchUses   = llm.WebSearchUses
	fileFormatHelp  = llm.FileFormatHelp
	editFormatHelp  = llm.EditFormatHelp
)

var (
	claudePrices       = llm.ClaudePrices
	usageCost          = llm.UsageCost
	estimateCost       = llm.EstimateCost
	callClaude         = llm.CallClaude
	callOpenRouter     = llm.CallOpenRouter
	parseFileBlocks    = llm.ParseFileBlocks
	extractJSON        = llm.ExtractJSON
	openRouterEstimate = llm.OpenRouterEstimate
	openRouterLabel    = llm.OpenRouterLabel
	toolDefs           = llm.ToolDefs
	wireCalls          = llm.WireCalls
	fromWireCalls      = llm.FromWireCalls
)

// openRouterCatalog is the shared OpenRouter model list.
func openRouterCatalog() *llm.ORCatalog { return llm.OpenRouterModels }
