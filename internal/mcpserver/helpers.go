package mcpserver

import (
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func boolPtr(b bool) *bool { return &b }

// readOnly marks a tool that only reads 9router.
func readOnly() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(false)}
}

// probing marks a tool that sends real requests to upstream AI providers
// (costs a little quota, updates 9router's test status) but changes no config.
func probing() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(true)}
}

// changing marks a tool that changes 9router configuration.
func changing() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{DestructiveHint: boolPtr(true), OpenWorldHint: boolPtr(false)}
}

// has reports whether s contains sub, case-insensitively ("" matches everything).
func has(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

// done is the result of a changing tool.
type done struct {
	DryRun bool   `json:"dry_run,omitempty"`
	Action string `json:"action"`
	Result any    `json:"result,omitempty"`
}

// addTool registers a tool whose input accepts extra properties. Models (Gemini
// via ZeroClaw) add fields such as "reason" to calls; rejecting them made the
// agent loop on other tools instead of answering.
func addTool[In, Out any](s *mcp.Server, t *mcp.Tool, h mcp.ToolHandlerFor[In, Out]) {
	sch, err := jsonschema.For[In](nil)
	if err != nil {
		panic(fmt.Sprintf("tool %s: %v", t.Name, err))
	}
	sch.AdditionalProperties = nil
	t.InputSchema = sch
	mcp.AddTool(s, t, h)
}
