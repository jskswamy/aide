package sessionctl

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/jskswamy/aide/internal/session"
)

const defaultClientTimeout = 30 * time.Second

// Client calls a running aide instance's control Unix domain socket.
type Client struct {
	sockPath string
	httpCli  *http.Client
}

// NewClient creates a Client targeting sockPath.
func NewClient(sockPath string) *Client {
	return &Client{
		sockPath: sockPath,
		httpCli: &http.Client{
			Timeout: defaultClientTimeout,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", sockPath)
				},
			},
		},
	}
}

// Inspect calls GET /v1/inspect.
func (c *Client) Inspect(ctx context.Context) (InspectResponse, error) {
	var out InspectResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/inspect", nil, nil, &out); err != nil {
		return InspectResponse{}, err
	}
	return out, nil
}

// Stage calls POST /v1/stage.
func (c *Client) Stage(ctx context.Context, req StageRequest) (StageResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return StageResponse{}, fmt.Errorf("sessionctl: encoding stage request: %w", err)
	}
	var out StageResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/stage", body, nil, &out); err != nil {
		return StageResponse{}, err
	}
	return out, nil
}

// Apply calls POST /v1/apply with raw ChangeSet JSON (or "{}" when cs is nil)
// and signs the raw body hash with X-Aide-HMAC using key and aidePID.
func (c *Client) Apply(ctx context.Context, key []byte, aidePID int, cs *session.ChangeSet) (ApplyResponse, error) {
	var body []byte
	if cs == nil {
		body = []byte("{}")
	} else {
		var err error
		body, err = json.Marshal(cs)
		if err != nil {
			return ApplyResponse{}, fmt.Errorf("sessionctl: encoding apply payload: %w", err)
		}
	}
	return c.postSignedApply(ctx, key, aidePID, body)
}

// ApplyReviewed calls POST /v1/apply with a signed ApplyRequest envelope
// binding the exact reviewed ChangeSet, its expected ChangeSetHash, and (when
// confirming staged state) ExpectedStagedHash so the server rejects the request
// with 409 Conflict if staging changed after inspection.
func (c *Client) ApplyReviewed(
	ctx context.Context,
	key []byte,
	aidePID int,
	cs *session.ChangeSet,
	expectedHash string,
	expectedStagedHash string,
) (ApplyResponse, error) {
	req := ApplyRequest{
		ChangeSet:          cs,
		ChangeSetHash:      expectedHash,
		ExpectedStagedHash: expectedStagedHash,
	}
	body, err := json.Marshal(req)
	if err != nil {
		return ApplyResponse{}, fmt.Errorf("sessionctl: encoding apply request: %w", err)
	}
	return c.postSignedApply(ctx, key, aidePID, body)
}

func (c *Client) postSignedApply(ctx context.Context, key []byte, aidePID int, body []byte) (ApplyResponse, error) {
	mac := SignApply(key, aidePID, SHA256Hex(body))
	headers := map[string]string{
		"X-Aide-HMAC": mac,
	}
	var out ApplyResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/apply", body, headers, &out); err != nil {
		return ApplyResponse{}, err
	}
	return out, nil
}

// Discard calls POST /v1/discard.
func (c *Client) Discard(ctx context.Context) (DiscardResponse, error) {
	var out DiscardResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/discard", []byte("{}"), nil, &out); err != nil {
		return DiscardResponse{}, err
	}
	return out, nil
}

// OpenModal calls POST /v1/open-modal.
func (c *Client) OpenModal(ctx context.Context, req OpenModalRequest) (OpenModalResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return OpenModalResponse{}, fmt.Errorf("sessionctl: encoding open-modal request: %w", err)
	}
	var out OpenModalResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/open-modal", body, nil, &out); err != nil {
		return OpenModalResponse{}, err
	}
	return out, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, body []byte, headers map[string]string, dst any) error {
	if err := ValidateSocketPath(c.sockPath); err != nil {
		return err
	}
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://aide.local"+path, bodyReader)
	if err != nil {
		return fmt.Errorf("sessionctl: creating request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := c.httpCli.Do(req)
	if err != nil {
		return fmt.Errorf("sessionctl: calling %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*maxControlBodyBytes))
	if err != nil {
		return fmt.Errorf("sessionctl: reading response from %s %s: %w", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errResp ErrorResponse
		if uerr := json.Unmarshal(respBytes, &errResp); uerr == nil && errResp.Error != "" {
			return &APIError{
				StatusCode: resp.StatusCode,
				Code:       errResp.Code,
				Message:    errResp.Error,
			}
		}
		return &APIError{
			StatusCode: resp.StatusCode,
			Message:    string(bytes.TrimSpace(respBytes)),
		}
	}
	if dst != nil {
		if err := json.Unmarshal(respBytes, dst); err != nil {
			return fmt.Errorf("sessionctl: decoding response from %s %s: %w", method, path, err)
		}
	}
	return nil
}
