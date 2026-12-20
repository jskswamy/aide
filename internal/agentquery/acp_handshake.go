package agentquery

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type acpStage int

const (
	stageInit acpStage = iota
	stageNewSession
	stageSetModel
	stagePrompt
)

type acpMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

type acpAvailableModel struct {
	ModelID string `json:"modelId"`
	Name    string `json:"name"`
}

type acpSessionNewResult struct {
	SessionID string `json:"sessionId"`
	Models    *struct {
		CurrentModelID  string              `json:"currentModelId"`
		AvailableModels []acpAvailableModel `json:"availableModels"`
	} `json:"models"`
}

type acpHandshakeResult struct {
	SessionID     string
	PromptReqID   int
	SelectedModel string
	SetModelErr   string
}

// selectACPLowModel inspects a session/new JSON-RPC result and returns the
// verified -low sibling of currentModelId when currentModelId ends with
// -high, -xhigh, or -medium and that exact candidate exists in availableModels.
func selectACPLowModel(result json.RawMessage) (string, bool) {
	if len(bytes.TrimSpace(result)) == 0 {
		return "", false
	}
	var nr acpSessionNewResult
	if err := json.Unmarshal(result, &nr); err != nil || nr.Models == nil {
		return "", false
	}
	cur := strings.TrimSpace(nr.Models.CurrentModelID)
	if cur == "" {
		return "", false
	}
	var candidate string
	for _, suffix := range []string{"-xhigh", "-high", "-medium"} {
		if prefix, ok := strings.CutSuffix(cur, suffix); ok && prefix != "" {
			candidate = prefix + "-low"
			break
		}
	}
	if candidate == "" {
		return "", false
	}
	for _, m := range nr.Models.AvailableModels {
		if m.ModelID == candidate {
			return candidate, true
		}
	}
	return "", false
}

// runACPHandshake executes the shared ACP initialize -> session/new ->
// optional session/set_model handshake up to stagePrompt.
// It returns PromptReqID == 3 when no model downshift was sent, or 4 when
// session/set_model was sent with id=3. Errors from session/set_model are
// recorded via onDiag and treated as non-fatal so the caller continues on
// currentModelId.
func runACPHandshake(
	ctx context.Context,
	sc *bufio.Scanner,
	sendJSON func(any) error,
	cfg SessionConfig,
	sockPath, bridgeToken string,
	onDiag func(string),
) (acpHandshakeResult, error) {
	var res acpHandshakeResult

	// 1. initialize (disable client-side fs and terminal so agy reads workspace
	// files strictly through its own OS-sandboxed process).
	if err := sendJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": 1,
			"clientCapabilities": map[string]any{
				"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
				"terminal": false,
			},
			"clientInfo": map[string]any{"name": "aide", "version": "1.0.0"},
		},
	}); err != nil {
		return res, err
	}

	aideBin := cfg.AideBinary
	if aideBin == "" {
		aideBin, _ = os.Executable()
	}
	if aideBin == "" {
		aideBin = "aide"
	}
	acpCWD := cfg.ProjectRoot
	if cfg.Role == RoleConversationRanker || acpCWD == "" {
		acpCWD = filepath.Dir(sockPath)
	}

	stage := stageInit
	var targetModel string

	for stage != stagePrompt {
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		default:
		}
		if !sc.Scan() {
			rerr := sc.Err()
			if rerr == nil {
				rerr = io.EOF
			}
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			return res, rerr
		}
		trimmed := bytes.TrimSpace(sc.Bytes())
		if len(trimmed) == 0 {
			continue
		}
		var msg acpMessage
		if json.Unmarshal(trimmed, &msg) != nil {
			continue
		}
		// Handle server -> client callback requests with strict lockdown.
		if msg.Method != "" && len(msg.ID) > 0 && !bytes.Equal(msg.ID, []byte("null")) {
			handleACPCallback(sendJSON, msg.ID, msg.Method, msg.Params, cfg)
			continue
		}
		// Check session/set_model response ID before the fatal msg.Error guard:
		// a model-downshift RPC error is non-fatal and continues on currentModelId.
		if stage == stageSetModel && bytes.Equal(msg.ID, []byte("3")) {
			if msg.Error != nil {
				res.SetModelErr = fmt.Sprintf("acp session/set_model(%s) error %d: %s", targetModel, msg.Error.Code, msg.Error.Message)
				if onDiag != nil {
					onDiag(res.SetModelErr + "\n")
				}
			} else {
				res.SelectedModel = targetModel
			}
			stage = stagePrompt
			continue
		}
		if msg.Error != nil && len(msg.ID) > 0 {
			return res, fmt.Errorf("acp error %d: %s", msg.Error.Code, msg.Error.Message)
		}
		switch stage {
		case stageInit:
			if bytes.Equal(msg.ID, []byte("1")) {
				stage = stageNewSession
				if err := sendJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      2,
					"method":  "session/new",
					"params": map[string]any{
						"cwd": acpCWD,
						"mcpServers": []map[string]any{
							{
								"name":    "aide",
								"command": aideBin,
								"args":    []string{"__mcp-bridge", "--socket", sockPath},
								"env":     []map[string]string{{"name": BridgeTokenEnvKey, "value": bridgeToken}},
							},
						},
					},
				}); err != nil {
					return res, err
				}
			}
		case stageNewSession:
			if bytes.Equal(msg.ID, []byte("2")) {
				var nr struct {
					SessionID string `json:"sessionId"`
				}
				_ = json.Unmarshal(msg.Result, &nr)
				res.SessionID = nr.SessionID
				if lowModel, ok := selectACPLowModel(msg.Result); ok {
					targetModel = lowModel
					res.PromptReqID = 4
					stage = stageSetModel
					if err := sendJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      3,
						"method":  "session/set_model",
						"params": map[string]any{
							"sessionId": res.SessionID,
							"modelId":   lowModel,
						},
					}); err != nil {
						return res, err
					}
				} else {
					res.PromptReqID = 3
					stage = stagePrompt
				}
			}
		case stageSetModel, stagePrompt:
			// stageSetModel response (id=3) is handled before the fatal error guard;
			// stagePrompt exits the loop.
		}
	}

	return res, nil
}
