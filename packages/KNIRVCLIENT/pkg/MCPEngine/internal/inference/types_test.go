package inference

import (
	"encoding/json"
	"testing"
)

func TestInstallationPlanJSONRoundTrip(t *testing.T) {
	plan := &InstallationPlan{
		RepoURL:    "https://github.com/user/repo",
		ServerName: "test-server",
		ServerType: "typescript",
		Prerequisites: []InstallStep{
			{Command: "npm install", Description: "Install deps", Elevated: false},
		},
		InstallSteps: []InstallStep{
			{Command: "npx test", Description: "Run test", Elevated: false},
		},
		RunCommand: RunSpec{
			Command:   "node",
			Args:      []string{"index.js"},
			Transport: "stdio",
		},
		Confidence: 0.85,
	}

	data, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}

	var decoded InstallationPlan
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}

	if decoded.RepoURL != plan.RepoURL {
		t.Errorf("expected %s, got %s", plan.RepoURL, decoded.RepoURL)
	}
	if decoded.ServerName != plan.ServerName {
		t.Errorf("expected %s, got %s", plan.ServerName, decoded.ServerName)
	}
	if len(decoded.InstallSteps) != 1 {
		t.Errorf("expected 1 install step, got %d", len(decoded.InstallSteps))
	}
	if decoded.Confidence != plan.Confidence {
		t.Errorf("expected %f, got %f", plan.Confidence, decoded.Confidence)
	}
}

func TestInstallStepDefault(t *testing.T) {
	step := InstallStep{}
	if step.Elevated {
		t.Error("Elevated should default to false")
	}
	if step.Optional {
		t.Error("Optional should default to false")
	}
}

func TestRepoSlugFromURL(t *testing.T) {
	slug := RepoSlugFromURL("https://github.com/org/repo-name")
	if slug != "org-repo-name" {
		t.Errorf("expected org-repo-name, got %s", slug)
	}
}

func TestRepoSlugFromURL_BadURL(t *testing.T) {
	slug := RepoSlugFromURL("not-a-url")
	if slug == "" {
		t.Error("expected non-empty slug even with bad URL")
	}
}

func TestRepoSlugFromURL_Empty(t *testing.T) {
	slug := RepoSlugFromURL("")
	if slug != "" {
		t.Errorf("expected empty slug for empty URL, got %s", slug)
	}
}

func TestDefaultPlanForRepo(t *testing.T) {
	plan := DefaultPlanForRepo("https://github.com/user/my-server")
	if plan == nil {
		t.Fatal("expected non-nil plan")
	}
	if plan.ServerName != "my-server" {
		t.Errorf("expected my-server, got %s", plan.ServerName)
	}
	if plan.RepoURL != "https://github.com/user/my-server" {
		t.Errorf("unexpected RepoURL: %s", plan.RepoURL)
	}
	if plan.ServerType != "typescript" {
		t.Errorf("expected typescript, got %s", plan.ServerType)
	}
	if plan.Confidence != 0.3 {
		t.Errorf("expected 0.3, got %f", plan.Confidence)
	}
	if len(plan.InstallSteps) != 1 {
		t.Errorf("expected 1 install step, got %d", len(plan.InstallSteps))
	}
}

func TestDefaultPlanForRepo_BadURL(t *testing.T) {
	plan := DefaultPlanForRepo("not-a-url")
	if plan == nil {
		t.Fatal("expected non-nil plan even with bad URL")
	}
	if plan.ServerName == "" {
		t.Errorf("expected non-empty server name")
	}
}

func TestParseGitHubURL(t *testing.T) {
	tests := []struct {
		url       string
		wantOwner string
		wantRepo  string
		wantErr   bool
	}{
		{"https://github.com/owner/repo", "owner", "repo", false},
		{"https://github.com/owner/repo.git", "owner", "repo", false},
		{"https://github.com/owner/repo/", "owner", "repo", false},
		{"git@github.com:owner/repo.git", "owner", "repo", false},
		{"invalid-url", "", "", true},
	}

	for _, tt := range tests {
		owner, repo, err := parseGitHubURL(tt.url)
		if tt.wantErr {
			if err == nil {
				t.Errorf("expected error for %s", tt.url)
			}
			continue
		}
		if err != nil {
			t.Errorf("unexpected error for %s: %v", tt.url, err)
			continue
		}
		if owner != tt.wantOwner {
			t.Errorf("expected owner %s, got %s", tt.wantOwner, owner)
		}
		if repo != tt.wantRepo {
			t.Errorf("expected repo %s, got %s", tt.wantRepo, repo)
		}
	}
}
