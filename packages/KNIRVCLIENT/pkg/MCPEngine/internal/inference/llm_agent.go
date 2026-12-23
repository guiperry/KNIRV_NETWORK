package inference

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"time"
)

type LLMProvider int

const (
	ProviderDeepSeek LLMProvider = iota
	ProviderGemini
)

type LLMAgent struct {
	deepseekKey string
	geminiKey   string
	httpClient  *http.Client
}

func NewLLMAgent(deepseekKey, geminiKey string) *LLMAgent {
	return &LLMAgent{
		deepseekKey: deepseekKey,
		geminiKey:   geminiKey,
		httpClient: &http.Client{
			Timeout: 60 * time.Second,
		},
	}
}

func (a *LLMAgent) AnalyzeRepository(ctx context.Context, repoCtx *RepoContext) (*InstallationPlan, error) {
	var lastErr error

	if a.deepseekKey != "" {
		plan, err := a.analyzeWithDeepSeek(ctx, repoCtx)
		if err == nil {
			return plan, nil
		}
		lastErr = err
	}

	if a.geminiKey != "" {
		plan, err := a.analyzeWithGemini(ctx, repoCtx)
		if err == nil {
			return plan, nil
		}
		lastErr = err
	}

	return nil, fmt.Errorf("all LLM providers failed: %w", lastErr)
}

func (a *LLMAgent) buildSystemPrompt() string {
	return `You are an expert MCP server installation analyst. Your output must be valid JSON matching the InstallationPlan schema.

Extract installation steps for the current platform (` + runtime.GOOS + `/` + runtime.GOARCH + `). Prefer the simplest approach. Flag any step requiring elevated privileges.

Output ONLY a valid JSON object matching this schema:
{
  "repo_url": "string",
  "server_name": "string",
  "server_type": "typescript|python|go|docker",
  "prerequisites": [{"command": "string","description": "string","elevated": bool,"platforms": ["linux","darwin","windows"],"optional": bool,"working_dir": "string"}],
  "install_steps": [{"command": "string","description": "string","elevated": bool,"platforms": ["linux","darwin","windows"],"optional": bool,"working_dir": "string"}],
  "run_command": {"command": "string","args": ["string"],"env": {},"transport": "stdio|sse|http","port": 0},
  "env_vars": [{"name": "string","description": "string","required": bool,"secret": bool,"example": "string"}],
  "mcp_config": {"command": "string","args": ["string"],"env": {},"type": "","url": ""},
  "confidence": 0.0,
  "notes": "string"
}`
}

func (a *LLMAgent) buildUserPrompt(repoCtx *RepoContext) string {
	var b strings.Builder

	b.WriteString("Repository: " + repoCtx.RepoURL + "\n")
	b.WriteString("Default Branch: " + repoCtx.DefaultBranch + "\n")
	b.WriteString("Primary Language: " + repoCtx.Language + "\n")
	b.WriteString("Stars: " + fmt.Sprintf("%d", repoCtx.Stars) + "\n\n")

	b.WriteString("=== README.md ===\n")
	b.WriteString(truncateString(repoCtx.README, 8000))
	b.WriteString("\n\n")

	if repoCtx.PackageJSON != "" {
		b.WriteString("=== package.json ===\n")
		b.WriteString(truncateString(repoCtx.PackageJSON, 4000))
		b.WriteString("\n\n")
	}

	if repoCtx.PyProject != "" {
		b.WriteString("=== pyproject.toml ===\n")
		b.WriteString(truncateString(repoCtx.PyProject, 4000))
		b.WriteString("\n\n")
	}

	if repoCtx.Dockerfile != "" {
		b.WriteString("=== Dockerfile ===\n")
		b.WriteString(truncateString(repoCtx.Dockerfile, 2000))
		b.WriteString("\n\n")
	}

	b.WriteString("Current platform: " + runtime.GOOS + "/" + runtime.GOARCH + "\n")
	b.WriteString("Based on the above repository contents, produce an InstallationPlan JSON. Output ONLY valid JSON, no other text.")

	return b.String()
}

func (a *LLMAgent) analyzeWithGemini(ctx context.Context, repoCtx *RepoContext) (*InstallationPlan, error) {
	payload := map[string]interface{}{
		"contents": []map[string]interface{}{
			{
				"parts": []map[string]string{
					{"text": a.buildSystemPrompt() + "\n\n" + a.buildUserPrompt(repoCtx)},
				},
			},
		},
		"generationConfig": map[string]interface{}{
			"temperature": 0.1,
			"maxOutputTokens": 4096,
		},
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	url := fmt.Sprintf("https://generativelanguage.googleapis.com/v1beta/models/gemini-2.0-flash:generateContent?key=%s", a.geminiKey)
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("gemini API error %d: %s", resp.StatusCode, string(respBody))
	}

	var result struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}

	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, err
	}

	if len(result.Candidates) == 0 {
		return nil, fmt.Errorf("gemini returned no candidates")
	}

	return a.parsePlanJSON(result.Candidates[0].Content.Parts[0].Text)
}

func (a *LLMAgent) analyzeWithDeepSeek(ctx context.Context, repoCtx *RepoContext) (*InstallationPlan, error) {
	payload := map[string]interface{}{
		"model": "deepseek-chat",
		"messages": []map[string]string{
			{"role": "system", "content": a.buildSystemPrompt()},
			{"role": "user", "content": a.buildUserPrompt(repoCtx)},
		},
		"temperature": 0.1,
		"max_tokens":  4096,
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.deepseek.com/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.deepseekKey)

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("deepseek API error %d: %s", resp.StatusCode, string(respBody))
	}

	var result struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}

	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, err
	}

	if len(result.Choices) == 0 {
		return nil, fmt.Errorf("deepseek returned no choices")
	}

	return a.parsePlanJSON(result.Choices[0].Message.Content)
}

func (a *LLMAgent) parsePlanJSON(content string) (*InstallationPlan, error) {
	content = strings.TrimSpace(content)
	if strings.HasPrefix(content, "```json") {
		content = strings.TrimPrefix(content, "```json")
		content = strings.TrimSuffix(content, "```")
	}
	if strings.HasPrefix(content, "```") {
		content = strings.TrimPrefix(content, "```")
		content = strings.TrimSuffix(content, "```")
	}
	content = strings.TrimSpace(content)

	var plan InstallationPlan
	if err := json.Unmarshal([]byte(content), &plan); err != nil {
		return nil, fmt.Errorf("failed to parse plan JSON: %w", err)
	}

	if plan.ServerName == "" {
		return nil, fmt.Errorf("plan missing server_name")
	}

	return &plan, nil
}

func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "\n... [truncated]"
}
