// Package gitlab provides the GitLab API client and CI target resolution.
package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Client struct {
	baseURL    string
	token      string
	tokenKind  TokenKind
	httpClient *http.Client
}

type TokenKind string

const (
	TokenKindJob     TokenKind = "job"
	TokenKindPrivate TokenKind = "private"
)

type Note struct {
	Author User   `json:"author"`
	ID     int    `json:"id"`
	Body   string `json:"body"`
}

type MergeRequest struct {
	IID           int
	State, SHA    string
	Author        User
	SourceProject int      `json:"source_project_id"`
	TargetProject int      `json:"target_project_id"`
	TargetBranch  string   `json:"target_branch"`
	Head          Pipeline `json:"head_pipeline"`
	Refs          struct {
		Base string `json:"base_sha"`
		Head string `json:"head_sha"`
	} `json:"diff_refs"`
	Description string `json:"description"`
}

type APIError struct {
	RetryAfter string
	Method     string
	Path       string
	Status     string
	StatusCode int
	Body       string
	Hint       string
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	message := fmt.Sprintf("gitlab API %s %s failed with %s: %s", e.Method, e.Path, e.Status, e.Body)
	if e.Hint != "" {
		message += "; " + e.Hint
	}
	return message
}

func New(baseURL, token string, tokenKind TokenKind) (*Client, error) {
	if baseURL == "" {
		return nil, fmt.Errorf("gitlab base URL is required")
	}
	if token == "" {
		return nil, fmt.Errorf("GitLab token is required")
	}
	if tokenKind == "" {
		tokenKind = TokenKindPrivate
	}
	return &Client{
		baseURL:   strings.TrimRight(baseURL, "/"),
		token:     token,
		tokenKind: tokenKind,
		httpClient: &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Timeout:       30 * time.Second,
		},
	}, nil
}

func (c *Client) ListMergeRequestNotes(ctx context.Context, projectID, mrIID string) ([]Note, error) {
	var notes []Note
	path := fmt.Sprintf("/projects/%s/merge_requests/%s/notes", url.PathEscape(projectID), url.PathEscape(mrIID))
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &notes, 0); err != nil {
		return nil, err
	}
	return notes, nil
}

func (c *Client) CreateMergeRequestNote(ctx context.Context, projectID, mrIID, body string) (Note, error) {
	var note Note
	payload := map[string]string{"body": body}
	path := fmt.Sprintf("/projects/%s/merge_requests/%s/notes", url.PathEscape(projectID), url.PathEscape(mrIID))
	if err := c.doJSON(ctx, http.MethodPost, path, payload, &note, 0); err != nil {
		return Note{}, err
	}
	return note, nil
}

func (c *Client) UpdateMergeRequestNote(ctx context.Context, projectID, mrIID string, noteID int, body string) (Note, error) {
	var note Note
	payload := map[string]string{"body": body}
	path := fmt.Sprintf("/projects/%s/merge_requests/%s/notes/%d", url.PathEscape(projectID), url.PathEscape(mrIID), noteID)
	if err := c.doJSON(ctx, http.MethodPut, path, payload, &note, 0); err != nil {
		return Note{}, err
	}
	return note, nil
}

func (c *Client) GetMergeRequest(ctx context.Context, projectID, mrIID string) (MergeRequest, error) {
	var mr MergeRequest
	path := fmt.Sprintf("/projects/%s/merge_requests/%s", url.PathEscape(projectID), url.PathEscape(mrIID))
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &mr, 0); err != nil {
		return MergeRequest{}, err
	}
	return mr, nil
}

func (c *Client) UpdateMergeRequestDescription(ctx context.Context, projectID, mrIID, description string) (MergeRequest, error) {
	var mr MergeRequest
	payload := map[string]string{"description": description}
	path := fmt.Sprintf("/projects/%s/merge_requests/%s", url.PathEscape(projectID), url.PathEscape(mrIID))
	if err := c.doJSON(ctx, http.MethodPut, path, payload, &mr, 0); err != nil {
		return MergeRequest{}, err
	}
	return mr, nil
}

func (c *Client) ProbeUpdateMergeRequestDescriptionAccess(ctx context.Context, projectID, mrIID string) error {
	mr, err := c.GetMergeRequest(ctx, projectID, mrIID)
	if err != nil {
		return err
	}
	_, err = c.UpdateMergeRequestDescription(ctx, projectID, mrIID, mr.Description)
	return err
}

func (c *Client) ProbeCreateMergeRequestNoteAccess(ctx context.Context, projectID, mrIID string) error {
	path := fmt.Sprintf("/projects/%s/merge_requests/%s/notes", url.PathEscape(projectID), url.PathEscape(mrIID))
	statusCode, _, err := c.do(ctx, http.MethodPost, path, map[string]string{}, 8192)
	if err == nil {
		return nil
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	switch statusCode {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return nil
	default:
		return err
	}
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, out any, maxResponseBytes int64) error {
	_, data, err := c.do(ctx, method, path, body, maxResponseBytes)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

func (c *Client) do(ctx context.Context, method, path string, body any, maxResponseBytes int64) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return 0, nil, err
	}
	switch c.tokenKind {
	case TokenKindJob:
		req.Header.Set("JOB-TOKEN", c.token)
	default:
		req.Header.Set("PRIVATE-TOKEN", c.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("gitlab API %s %s request failed: %w", method, path, err)
	}
	defer resp.Body.Close()
	bodyReader := io.Reader(resp.Body)
	if maxResponseBytes > 0 {
		bodyReader = io.LimitReader(resp.Body, maxResponseBytes)
	}
	data, err := io.ReadAll(bodyReader)
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		apiErr := &APIError{
			RetryAfter: resp.Header.Get("Retry-After"),
			Method:     method,
			Path:       path,
			Status:     resp.Status,
			StatusCode: resp.StatusCode,
			Body:       strings.TrimSpace(string(data)),
		}
		if c.tokenKind == TokenKindJob && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			apiErr.Hint = "CI_JOB_TOKEN is often read-only for merge request publishing, set GITLAB_API_TOKEN or use --gitlab-token"
		}
		return resp.StatusCode, nil, apiErr
	}
	return resp.StatusCode, data, nil
}
