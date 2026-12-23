package inference

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

type GitHubFetcher struct {
	httpClient *http.Client
	token      string
}

func NewGitHubFetcher(token string) *GitHubFetcher {
	return &GitHubFetcher{
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
		token: token,
	}
}

func (f *GitHubFetcher) FetchInstallationContext(ctx context.Context, repoURL string) (*RepoContext, error) {
	owner, repo, err := parseGitHubURL(repoURL)
	if err != nil {
		return nil, fmt.Errorf("invalid GitHub URL: %w", err)
	}

	defaultBranch, err := f.fetchDefaultBranch(ctx, owner, repo)
	if err != nil {
		defaultBranch = "main"
	}

	readme, err := f.fetchFile(ctx, owner, repo, defaultBranch, "README.md")
	if err != nil {
		readme, _ = f.fetchFile(ctx, owner, repo, defaultBranch, "README")
	}

	packageJSON, _ := f.fetchFile(ctx, owner, repo, defaultBranch, "package.json")
	pyProject, _ := f.fetchFile(ctx, owner, repo, defaultBranch, "pyproject.toml")
	dockerfile, _ := f.fetchFile(ctx, owner, repo, defaultBranch, "Dockerfile")

	stars := 0
	language := ""
	if repoInfo, err := f.fetchRepoInfo(ctx, owner, repo); err == nil {
		stars = repoInfo.Stars
		language = repoInfo.Language
	}

	return &RepoContext{
		RepoURL:       repoURL,
		DefaultBranch: defaultBranch,
		README:        readme,
		PackageJSON:   packageJSON,
		PyProject:     pyProject,
		Dockerfile:    dockerfile,
		Stars:         stars,
		Language:      language,
	}, nil
}

func (f *GitHubFetcher) fetchDefaultBranch(ctx context.Context, owner, repo string) (string, error) {
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s", owner, repo)
	req, err := http.NewRequestWithContext(ctx, "GET", apiURL, nil)
	if err != nil {
		return "", err
	}
	f.setHeaders(req)

	resp, err := f.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden {
		return "main", nil
	}

	var result struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", err
	}

	return result.DefaultBranch, nil
}

type repoInfo struct {
	Stars    int    `json:"stargazers_count"`
	Language string `json:"language"`
}

func (f *GitHubFetcher) fetchRepoInfo(ctx context.Context, owner, repo string) (*repoInfo, error) {
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s", owner, repo)
	req, err := http.NewRequestWithContext(ctx, "GET", apiURL, nil)
	if err != nil {
		return nil, err
	}
	f.setHeaders(req)

	resp, err := f.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var info repoInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return nil, err
	}

	return &info, nil
}

func (f *GitHubFetcher) fetchFile(ctx context.Context, owner, repo, branch, filePath string) (string, error) {
	rawURL := fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/%s", owner, repo, branch, filePath)
	req, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	if err != nil {
		return "", err
	}

	resp, err := f.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("file not found: %s", filePath)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}

	return string(body), nil
}

func (f *GitHubFetcher) setHeaders(req *http.Request) {
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("User-Agent", "MCPEngine/1.0")
	if f.token != "" {
		req.Header.Set("Authorization", "Bearer "+f.token)
	}
}

func parseGitHubURL(rawURL string) (owner, repo string, err error) {
	rawURL = strings.TrimSpace(rawURL)

	if strings.HasPrefix(rawURL, "git@") {
		withoutPrefix := strings.TrimPrefix(rawURL, "git@")
		parts := strings.SplitN(withoutPrefix, ":", 2)
		if len(parts) == 2 && parts[0] == "github.com" {
			pathParts := strings.Split(strings.TrimSuffix(parts[1], ".git"), "/")
			if len(pathParts) >= 2 {
				return pathParts[0], pathParts[1], nil
			}
		}
		return "", "", fmt.Errorf("invalid SSH URL format")
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return "", "", err
	}

	if u.Host != "github.com" {
		return "", "", fmt.Errorf("not a github.com URL")
	}

	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 {
		return "", "", fmt.Errorf("invalid GitHub path: %s", u.Path)
	}

	owner = parts[0]
	repo = strings.TrimSuffix(parts[1], ".git")
	repo = strings.TrimSuffix(repo, "/")

	re := regexp.MustCompile(`[^a-zA-Z0-9_-]`)
	repo = re.ReplaceAllString(repo, "")

	if owner == "" || repo == "" {
		return "", "", fmt.Errorf("could not parse owner/repo from URL")
	}

	return owner, repo, nil
}

func RepoSlugFromURL(rawURL string) string {
	owner, repo, err := parseGitHubURL(rawURL)
	if err != nil {
		re := regexp.MustCompile(`[^a-zA-Z0-9_-]`)
		s := re.ReplaceAllString(rawURL, "-")
		return strings.Trim(s, "-")
	}
	return fmt.Sprintf("%s-%s", owner, repo)
}

func DefaultPlanForRepo(repoURL string) *InstallationPlan {
	_, repo, err := parseGitHubURL(repoURL)
	serverName := repo
	if err != nil || serverName == "" {
		slug := RepoSlugFromURL(repoURL)
		serverName = slug
	}

	return &InstallationPlan{
		RepoURL:    repoURL,
		ServerName: serverName,
		ServerType: "typescript",
		Prerequisites: []InstallStep{},
		InstallSteps: []InstallStep{
			{
				Command:     fmt.Sprintf("npx -y %s", serverName),
				Description: fmt.Sprintf("Install %s via npx", serverName),
				Elevated:    false,
				Platforms:   []string{"linux", "darwin", "windows"},
				Optional:    false,
			},
		},
		RunCommand: RunSpec{
			Command:   "npx",
			Args:      []string{serverName},
			Env:       make(map[string]string),
			Transport: "stdio",
		},
		EnvVars:    []EnvVarSpec{},
		MCPConfig: MCPConfigSpec{
			Command: "npx",
			Args:    []string{"-y", serverName},
			Env:     make(map[string]string),
		},
		Confidence: 0.3,
		Notes:      "Fallback plan — could not infer from repository contents",
	}
}

func (rc *RepoContext) HasPythonProject() bool {
	return rc.PyProject != "" || rc.Language == "Python"
}

func (rc *RepoContext) HasNodeProject() bool {
	return rc.PackageJSON != "" || rc.Language == "TypeScript" || rc.Language == "JavaScript"
}

func (rc *RepoContext) HasDockerProject() bool {
	return rc.Dockerfile != ""
}

func mergePath(base, p string) string {
	base = strings.TrimSuffix(base, "/")
	p = strings.TrimPrefix(p, "/")
	return base + "/" + p
}

func cleanURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	return u.String()
}

func (f *GitHubFetcher) fetchDirContents(ctx context.Context, owner, repo, branch, dirPath string) ([]string, error) {
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/contents/%s?ref=%s", owner, repo, dirPath, branch)
	req, err := http.NewRequestWithContext(ctx, "GET", apiURL, nil)
	if err != nil {
		return nil, err
	}
	f.setHeaders(req)

	resp, err := f.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var items []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&items); err != nil {
		return nil, err
	}

	var files []string
	for _, item := range items {
		if item.Type == "file" {
			files = append(files, path.Join(dirPath, item.Name))
		}
	}

	return files, nil
}

func (f *GitHubFetcher) FetchInstallationContextWithFileHints(ctx context.Context, repoURL string) (*RepoContext, error) {
	ctx0, err := f.FetchInstallationContext(ctx, repoURL)
	if err != nil {
		return nil, err
	}

	owner, repo, err := parseGitHubURL(repoURL)
	if err != nil {
		return ctx0, nil
	}

	branch := ctx0.DefaultBranch

	if ctx0.PackageJSON == "" {
		rootFiles, err := f.fetchDirContents(ctx, owner, repo, branch, "")
		if err == nil {
			for _, file := range rootFiles {
				if file == "package.json" {
					content, err := f.fetchFile(ctx, owner, repo, branch, "package.json")
					if err == nil {
						ctx0.PackageJSON = content
					}
				}
			}
		}
	}

	return ctx0, nil
}
