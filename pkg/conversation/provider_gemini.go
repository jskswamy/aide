package conversation

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
)

type geminiProvider struct{}

func (geminiProvider) Name() string { return "gemini" }

// ReadTurns locates tmp/<proj>/chats/*.json matching id inside store.Roots via
// openStoreRoot and unconditionally rejects/skips whole JSON files exceeding
// maxBytes (regardless of opts.RejectOversized).
func (geminiProvider) ReadTurns(ctx context.Context, store Store, id string, opts ReadOptions) ([]Turn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !IsValidSessionID(id) {
		return nil, fmt.Errorf("conversation: invalid session id")
	}
	maxBytes := opts.MaxInputBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxInputBytes
	}

	for _, rootDir := range store.Roots {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		root, err := openStoreRoot(rootDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		turns, matched, rerr := readGeminiFromRoot(ctx, root, id, maxBytes, opts.ExactSecrets)
		_ = root.Close()
		if rerr != nil {
			return nil, rerr
		}
		if matched {
			return turns, nil
		}
	}
	return nil, nil
}

func readGeminiFromRoot(ctx context.Context, root *os.Root, id string, maxBytes int64, exactSecrets []string) ([]Turn, bool, error) {
	tmpInfo, err := root.Lstat("tmp")
	if err != nil || tmpInfo.Mode()&os.ModeSymlink != 0 || !tmpInfo.IsDir() {
		return nil, false, nil
	}
	projEntries, err := fs.ReadDir(root.FS(), "tmp")
	if err != nil {
		return nil, false, nil
	}
	for _, pe := range projEntries {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		if !pe.IsDir() || pe.Type()&os.ModeSymlink != 0 {
			continue
		}
		chatsRel := path.Join("tmp", pe.Name(), "chats")
		chatsInfo, cerr := root.Lstat(chatsRel)
		if cerr != nil || chatsInfo.Mode()&os.ModeSymlink != 0 || !chatsInfo.IsDir() {
			continue
		}
		chatEntries, rerr := fs.ReadDir(root.FS(), chatsRel)
		if rerr != nil {
			continue
		}
		for _, fe := range chatEntries {
			if ctx.Err() != nil {
				return nil, false, ctx.Err()
			}
			if !fe.Type().IsRegular() || !strings.HasSuffix(fe.Name(), ".json") {
				continue
			}
			rel := path.Join(chatsRel, fe.Name())
			f, info, oerr := openRegularInRoot(root, rel)
			if oerr != nil {
				continue
			}
			// Always enforce MaxInputBytes on whole JSON files regardless of opts.RejectOversized.
			if info.Size() > maxBytes {
				_ = f.Close()
				continue
			}
			data, derr := io.ReadAll(io.LimitReader(f, maxBytes+1))
			_ = f.Close()
			if derr != nil || int64(len(data)) > maxBytes {
				continue
			}
			var doc struct {
				SessionID string `json:"sessionId"`
				ID        string `json:"id"`
				Messages  []struct {
					Type      string          `json:"type"`
					Role      string          `json:"role"`
					Content   json.RawMessage `json:"content"`
					ToolCalls []struct {
						Name string `json:"name"`
					} `json:"toolCalls"`
				} `json:"messages"`
			}
			if json.Unmarshal(data, &doc) != nil {
				continue
			}
			if strings.TrimSpace(doc.SessionID) != id && strings.TrimSpace(doc.ID) != id {
				continue
			}
			var turns []Turn
			for _, m := range doc.Messages {
				role := strings.ToLower(cmp.Or(m.Type, m.Role))
				switch role {
				case RoleUser:
				case "gemini", "model", RoleAssistant:
					role = RoleAssistant
				default:
					continue
				}
				rawText, tools, _ := jsonlParseContentBlocks(m.Content)
				for _, tc := range m.ToolCalls {
					if name := strings.TrimSpace(tc.Name); name != "" {
						tools = jsonlAppendUnique(tools, name)
					}
				}
				scrubbed := sanitizeTurnText(ScrubText(cleanTurnText(rawText), exactSecrets))
				if scrubbed == "" && len(tools) == 0 {
					continue
				}
				turns = append(turns, Turn{Role: role, Text: scrubbed, ToolNames: tools})
			}
			return jsonlTrimOldestTurns(turns, maxBytes), true, nil
		}
	}
	return nil, false, nil
}
