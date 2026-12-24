package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/onlyboxes/onlyboxes/console/internal/config"
)

func normalizeToolCapabilityKey(value string) string {
	return strings.TrimSpace(strings.ToLower(value))
}

func isCapabilityHidden(hiddenTools map[string]bool, capability string) bool {
	key := normalizeToolCapabilityKey(capability)
	return key != "" && hiddenTools[key]
}

func NewMCPHandler(
	dispatcher CommandDispatcher,
	hiddenTools map[string]bool,
	exportStore ExportStore,
	exportPrefix string,
	exportUploadTTL time.Duration,
	exportDownloadTTL time.Duration,
	exportReturnSchema string,
	computerUseSessionIDPrefix string,
	toolOverrides map[string]config.MCPToolOverride,
) http.Handler {
	logger := slog.Default()
	server := mcp.NewServer(&mcp.Implementation{
		Name:    mcpServerName,
		Version: mcpServerVersion,
	}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{
			Logging: &mcp.LoggingCapabilities{},
		},
	})

	builtinDefaultNames := map[string]struct{}{
		"echo":         {},
		"pythonExec":   {},
		"terminalExec": {},
		"computerUse":  {},
		"readImage":    {},
		"exportFile":   {},
	}
	nameToCapabilityID := make(map[string]string, len(builtinDefaultNames))
	resolveExposedName := func(capabilityID string, override *string) string {
		final := applyToolNameOverride(capabilityID, override, logger, capabilityID)
		if final != capabilityID {
			if _, ok := builtinDefaultNames[final]; ok {
				logger.Warn("MCP tool name override collides with another tool's built-in name; falling back to default",
					"tool", capabilityID, "override", final, "conflictsWith", final)
				final = capabilityID
			} else if owner, ok := nameToCapabilityID[final]; ok && owner != capabilityID {
				logger.Warn("MCP tool name override already in use by another tool; falling back to default",
					"tool", capabilityID, "override", final, "owner", owner)
				final = capabilityID
			}
		}
		if owner, ok := nameToCapabilityID[final]; ok && owner != capabilityID {
			logger.Error("MCP tool default name already taken by another tool's override; aborting MCP server registration",
				"tool", capabilityID, "name", final, "owner", owner)
			panic("onlyboxes: duplicate MCP tool name " + final + " for capability " + capabilityID)
		}
		nameToCapabilityID[final] = capabilityID
		return final
	}

	buildTool := func(
		capID, defaultTitle, defaultDesc string,
		readOnly, destructive, idempotent, openWorld bool,
		inputSchema, outputSchema map[string]any,
	) *mcp.Tool {
		override := toolOverrides[capID]
		title := applyToolStringOverride("title", defaultTitle, override.Title, logger, capID)
		tool := &mcp.Tool{
			Title:       title,
			Name:        resolveExposedName(capID, override.Name),
			Description: applyToolStringOverride("description", defaultDesc, override.Description, logger, capID),
			Annotations: &mcp.ToolAnnotations{
				Title:           title,
				ReadOnlyHint:    readOnly,
				DestructiveHint: boolPtr(destructive),
				IdempotentHint:  idempotent,
				OpenWorldHint:   boolPtr(openWorld),
			},
			InputSchema: applyInputSchemaOverride(inputSchema, override.ParamDescriptions, logger, capID),
		}
		if outputSchema != nil {
			tool.OutputSchema = outputSchema
		}
		return tool
	}

	mcp.AddTool(server, buildTool("echo", mcpEchoToolTitle, mcpEchoToolDescription, true, false, true, false, mcpEchoInputSchema, mcpEchoOutputSchema),
		func(ctx context.Context, _ *mcp.CallToolRequest, input mcpEchoToolInput) (*mcp.CallToolResult, mcpEchoToolOutput, error) {
			return handleMCPEchoTool(ctx, dispatcher, input)
		})
	mcp.AddTool(server, buildTool("pythonExec", mcpPythonExecToolTitle, mcpPythonExecToolDescription, false, true, false, true, mcpPythonExecInputSchema, mcpPythonExecOutputSchema),
		func(ctx context.Context, _ *mcp.CallToolRequest, input mcpPythonExecToolInput) (*mcp.CallToolResult, mcpPythonExecToolOutput, error) {
			return handleMCPPythonExecTool(ctx, dispatcher, input)
		})
	mcp.AddTool(server, buildTool("terminalExec", mcpTerminalExecToolTitle, mcpTerminalExecToolDescription, false, true, false, true, mcpTerminalExecInputSchema, mcpTerminalExecOutputSchema),
		func(ctx context.Context, _ *mcp.CallToolRequest, input mcpTerminalExecToolInput) (*mcp.CallToolResult, mcpTerminalExecToolOutput, error) {
			return handleMCPTerminalExecTool(ctx, dispatcher, input)
		})
	mcp.AddTool(server, buildTool("computerUse", mcpComputerUseToolTitle, mcpComputerUseToolDescription, false, true, false, true, mcpComputerUseInputSchema, mcpComputerUseOutputSchema),
		func(ctx context.Context, _ *mcp.CallToolRequest, input mcpComputerUseToolInput) (*mcp.CallToolResult, mcpComputerUseToolOutput, error) {
			return handleMCPComputerUseTool(ctx, dispatcher, input)
		})
	mcp.AddTool(server, buildTool("readImage", mcpReadImageToolTitle, mcpReadImageToolDescription, true, false, true, false, mcpReadImageInputSchema, nil),
		func(ctx context.Context, _ *mcp.CallToolRequest, input mcpReadImageToolInput) (*mcp.CallToolResult, any, error) {
			return handleMCPReadImageTool(ctx, dispatcher, computerUseSessionIDPrefix, input)
		})
	if exportStore != nil && strings.TrimSpace(exportPrefix) != "" {
		mcp.AddTool(server, buildTool("exportFile", mcpExportFileToolTitle, mcpExportFileToolDescription, true, false, false, false, mcpExportFileInputSchema, exportFileOutputSchemaForMode(exportReturnSchema)),
			func(ctx context.Context, _ *mcp.CallToolRequest, input mcpExportFileToolInput) (*mcp.CallToolResult, mcpExportFileToolOutput, error) {
				return handleMCPExportFileTool(ctx, dispatcher, exportStore, exportPrefix, exportUploadTTL, exportDownloadTTL, exportReturnSchema, computerUseSessionIDPrefix, input)
			})
	}

	if len(hiddenTools) > 0 {
		server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				result, err := next(ctx, method, req)
				if err != nil || method != "tools/list" {
					return result, err
				}
				listResult, ok := result.(*mcp.ListToolsResult)
				if !ok || listResult == nil {
					return result, nil
				}
				filtered := make([]*mcp.Tool, 0, len(listResult.Tools))
				for _, tool := range listResult.Tools {
					if tool == nil {
						continue
					}
					capID, ok := nameToCapabilityID[tool.Name]
					if !ok {
						capID = tool.Name
					}
					if !isCapabilityHidden(hiddenTools, capID) {
						filtered = append(filtered, tool)
					}
				}
				listResult.Tools = filtered
				return listResult, nil
			}
		})
	}

	return mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server {
		return server
	}, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
	})
}
