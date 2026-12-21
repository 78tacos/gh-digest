package github

import (
	"context"
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fakeRunner struct {
	outputs map[string][]byte
	stderrs map[string][]byte
	errs    map[string]error
	calls   []string
	argv    [][]string
}

func (f *fakeRunner) Output(_ context.Context, name string, args ...string) (stdout, stderr []byte, err error) {
	key := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, key)
	f.argv = append(f.argv, append([]string{name}, args...))
	if err, ok := f.errs[key]; ok {
		return f.outputs[key], f.stderrs[key], err
	}
	if out, ok := f.outputs[key]; ok {
		return out, f.stderrs[key], nil
	}
	// Match by API path (args[1] after "api").
	if len(args) >= 2 && args[0] == "api" {
		pathKey := args[1]
		for k, out := range f.outputs {
			if strings.Contains(k, "api "+pathKey) {
				if err, ok := f.errs[k]; ok {
					return out, f.stderrs[k], err
				}
				return out, f.stderrs[k], nil
			}
		}
	}
	return nil, nil, errors.New("unexpected command: " + key)
}

func TestClientLoadParsesAPIPayloads(t *testing.T) {
	runner := &fakeRunner{outputs: map[string][]byte{
		"gh api user": []byte(`{"login":"octocat"}`),
		"gh api notifications": []byte(`[
			{
				"id": "1",
				"unread": true,
				"reason": "mention",
				"updated_at": "2026-09-16T14:00:00Z",
				"subject": {
					"title": "Add digest CLI",
					"url": "https://api.github.com/repos/acme/api/issues/88",
					"type": "PullRequest"
				},
				"repository": {
					"full_name": "acme/api",
					"html_url": "https://github.com/acme/api"
				}
			}
		]`),
		"gh api search/issues": []byte(`{
			"items": [
				{
					"title": "Add digest CLI",
					"number": 88,
					"html_url": "https://github.com/acme/api/pull/88",
					"updated_at": "2026-09-16T14:00:00Z",
					"comments": 3,
					"repository_url": "https://api.github.com/repos/acme/api",
					"pull_request": {"url": "https://api.github.com/repos/acme/api/pulls/88"},
					"user": {"login": "octocat"}
				}
			]
		}`),
	}}

	c := &Client{Runner: runner}
	snap, err := c.Load(context.Background(), LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if snap.User.Login != "octocat" {
		t.Fatalf("login = %q", snap.User.Login)
	}
	if len(snap.Notifications) != 1 {
		t.Fatalf("notifications = %d", len(snap.Notifications))
	}
	n := snap.Notifications[0]
	if n.Repo != "acme/api" || n.Number != 88 || n.HTMLURL != "https://github.com/acme/api/pull/88" {
		t.Fatalf("notification = %+v", n)
	}
	if len(snap.Authored) != 1 || snap.Authored[0].Author != "octocat" {
		t.Fatalf("authored = %+v", snap.Authored)
	}
	if len(snap.ReviewRequested) != 1 || len(snap.Assigned) != 1 {
		t.Fatalf("expected each PR search to return 1 item")
	}
}

func TestClientLoadIgnoresStderrWarnings(t *testing.T) {
	// gh often prints upgrade/config warnings on stderr while still exiting 0
	// with valid JSON on stdout. CombinedOutput would merge those and break
	// json.Unmarshal; Output must keep streams separate.
	warn := []byte("A new release of gh is available: 2.40.0 → 2.41.0\n")
	runner := &fakeRunner{
		outputs: map[string][]byte{
			"gh api user":          []byte(`{"login":"octocat"}`),
			"gh api notifications": []byte(`[]`),
			"gh api search/issues": []byte(`{"items":[]}`),
		},
		stderrs: map[string][]byte{
			"gh api user":          warn,
			"gh api notifications": warn,
			"gh api search/issues": warn,
		},
	}
	snap, err := (&Client{Runner: runner}).Load(context.Background(), LoadOptions{})
	if err != nil {
		t.Fatalf("stderr warning broke JSON decode: %v", err)
	}
	if snap.User.Login != "octocat" {
		t.Fatalf("login = %q", snap.User.Login)
	}
}

func TestClientLoadAuthError(t *testing.T) {
	runner := &fakeRunner{
		outputs: map[string][]byte{
			"gh api user": []byte(`{"message":"Requires authentication"}`),
		},
		errs: map[string]error{
			"gh api user": errors.New("exit status 1: HTTP 401"),
		},
	}
	_, err := (&Client{Runner: runner}).Load(context.Background(), LoadOptions{})
	if err == nil || !strings.Contains(err.Error(), "gh auth login") {
		t.Fatalf("got %v, want auth hint", err)
	}
}

func TestClientLoadMissingGh(t *testing.T) {
	runner := &fakeRunner{
		errs: map[string]error{
			"gh api user": &exec.Error{Name: "gh", Err: exec.ErrNotFound},
		},
		outputs: map[string][]byte{},
	}
	_, err := (&Client{Runner: runner}).Load(context.Background(), LoadOptions{})
	if err == nil || !strings.Contains(err.Error(), "GitHub CLI") {
		t.Fatalf("got %v, want install hint", err)
	}
}

func TestWrapGHErrorIntegrationToken(t *testing.T) {
	err := wrapGHError(
		errors.New("exit status 1"),
		[]byte(`{"message":"Resource not accessible by integration","status":"403"}`),
		[]byte(`gh: Resource not accessible by integration (HTTP 403)`),
	)
	if err == nil || !strings.Contains(err.Error(), "gh auth login") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), "documentation_url") {
		t.Fatalf("raw JSON leaked: %v", err)
	}
}

func TestParseTrailingNumberAndWebURL(t *testing.T) {
	if got := parseTrailingNumber("https://api.github.com/repos/acme/api/issues/41"); got != 41 {
		t.Fatalf("got %d", got)
	}
	if got := webURL("https://github.com/acme/api", "Issue", 41); got != "https://github.com/acme/api/issues/41" {
		t.Fatalf("got %q", got)
	}
	if got := repoFromGitHubURL("https://github.com/acme/api/pull/88"); got != "acme/api" {
		t.Fatalf("got %q", got)
	}
}

func TestNotificationsPassFlags(t *testing.T) {
	runner := &fakeRunner{outputs: map[string][]byte{
		"gh api user":          []byte(`{"login":"octocat"}`),
		"gh api notifications": []byte(`[]`),
		"gh api search/issues": []byte(`{"items":[]}`),
	}}
	since := time.Date(2026, 9, 15, 0, 0, 0, 0, time.UTC)
	_, err := (&Client{Runner: runner}).Load(context.Background(), LoadOptions{
		All:           true,
		Participating: true,
		Since:         since,
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(runner.calls, "\n")
	if !strings.Contains(joined, "all=true") || !strings.Contains(joined, "participating=true") {
		t.Fatalf("missing notification flags in calls:\n%s", joined)
	}
	if !strings.Contains(joined, "since=2026-09-15T00:00:00Z") {
		t.Fatalf("missing since in calls:\n%s", joined)
	}
}

// resolvedGHAPIMethod models gh api's HTTP method selection:
// GET by default, POST when -f/-F/--raw-field/--field is passed without -X/--method.
func resolvedGHAPIMethod(argv []string) string {
	method := ""
	hasFields := false
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case (arg == "-X" || arg == "--method") && i+1 < len(argv):
			method = argv[i+1]
			i++
		case strings.HasPrefix(arg, "-X="):
			method = strings.TrimPrefix(arg, "-X=")
		case strings.HasPrefix(arg, "--method="):
			method = strings.TrimPrefix(arg, "--method=")
		case arg == "-f" || arg == "-F" || arg == "--raw-field" || arg == "--field":
			hasFields = true
			i++
		case strings.HasPrefix(arg, "-f=") || strings.HasPrefix(arg, "-F=") ||
			strings.HasPrefix(arg, "--raw-field=") || strings.HasPrefix(arg, "--field="):
			hasFields = true
		}
	}
	if method != "" {
		return strings.ToUpper(method)
	}
	if hasFields {
		return "POST"
	}
	return "GET"
}

func TestLoadUsesExplicitGETForParameterizedAPICalls(t *testing.T) {
	runner := &fakeRunner{outputs: map[string][]byte{
		"gh api user":          []byte(`{"login":"octocat"}`),
		"gh api notifications": []byte(`[]`),
		"gh api search/issues": []byte(`{"items":[]}`),
	}}

	since := time.Date(2026, 9, 15, 12, 30, 0, 0, time.UTC)
	_, err := (&Client{Runner: runner}).Load(context.Background(), LoadOptions{
		All:           true,
		Participating: true,
		Since:         since,
	})
	if err != nil {
		t.Fatal(err)
	}

	want := [][]string{
		{"gh", "api", "user"},
		{"gh", "api", "notifications", "-X", "GET", "-F", "per_page=100", "-F", "all=true", "-F", "participating=true", "-F", "since=2026-09-15T12:30:00Z"},
		{"gh", "api", "search/issues", "-X", "GET", "-f", "q=is:open is:pr author:@me", "-F", "per_page=100"},
		{"gh", "api", "search/issues", "-X", "GET", "-f", "q=is:open is:pr review-requested:@me", "-F", "per_page=100"},
		{"gh", "api", "search/issues", "-X", "GET", "-f", "q=is:open is:pr assignee:@me", "-F", "per_page=100"},
	}

	if !reflect.DeepEqual(runner.argv, want) {
		t.Fatalf("argv mismatch:\ngot:  %#v\nwant: %#v", runner.argv, want)
	}

	for _, argv := range runner.argv {
		if got := resolvedGHAPIMethod(argv); got != "GET" {
			t.Fatalf("call %v resolved to HTTP %s, want GET", argv, got)
		}
	}
}

func TestDefaultOptionsNotificationsAndSearchUseExplicitGET(t *testing.T) {
	runner := &fakeRunner{outputs: map[string][]byte{
		"gh api user":          []byte(`{"login":"octocat"}`),
		"gh api notifications": []byte(`[]`),
		"gh api search/issues": []byte(`{"items":[]}`),
	}}

	_, err := (&Client{Runner: runner}).Load(context.Background(), LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if len(runner.argv) != 5 {
		t.Fatalf("got %d calls, want 5: %#v", len(runner.argv), runner.argv)
	}

	wantNotifs := []string{"gh", "api", "notifications", "-X", "GET", "-F", "per_page=100"}
	if !reflect.DeepEqual(runner.argv[1], wantNotifs) {
		t.Fatalf("notifications argv = %#v, want %#v", runner.argv[1], wantNotifs)
	}

	for _, argv := range runner.argv {
		if got := resolvedGHAPIMethod(argv); got != "GET" {
			t.Fatalf("call %v resolved to HTTP %s, want GET", argv, got)
		}
	}
}

func TestWrapGHError401Precision(t *testing.T) {
	// Non-401 error whose body/request ID happens to contain "401".
	err := wrapGHError(
		errors.New("exit status 1"),
		[]byte(`{"message":"Server Error (request_id: 940123)","status":"500"}`),
		[]byte(`gh: Server Error (HTTP 500)`),
	)
	if err == nil || strings.Contains(err.Error(), "not authenticated") {
		t.Fatalf("non-401 error misreported as auth failure: %v", err)
	}
	if !strings.Contains(err.Error(), "500 Server Error") {
		t.Fatalf("unexpected error: %v", err)
	}

	// JSON status "401" triggers auth hint even without "authentication" text.
	err = wrapGHError(
		errors.New("exit status 1"),
		[]byte(`{"message":"Bad credentials","status":"401"}`),
		nil,
	)
	if err == nil || !strings.Contains(err.Error(), "gh auth login") {
		t.Fatalf("JSON 401 got %v, want auth hint", err)
	}

	// "(HTTP 401)" on stderr triggers auth hint.
	err = wrapGHError(
		errors.New("exit status 1"),
		nil,
		[]byte(`gh: Bad credentials (HTTP 401)`),
	)
	if err == nil || !strings.Contains(err.Error(), "gh auth login") {
		t.Fatalf("(HTTP 401) got %v, want auth hint", err)
	}
}

func TestClientLoadSkipsExcludedSections(t *testing.T) {
	t.Run("notifs-only skips PR search API calls", func(t *testing.T) {
		runner := &fakeRunner{outputs: map[string][]byte{
			"gh api user":          []byte(`{"login":"octocat"}`),
			"gh api notifications": []byte(`[]`),
		}}
		_, err := (&Client{Runner: runner}).Load(context.Background(), LoadOptions{
			IncludeNotifications: true,
			IncludePRs:           false,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(runner.calls) != 2 {
			t.Fatalf("got %d calls %v, want 2 (user + notifications)", len(runner.calls), runner.calls)
		}
	})

	t.Run("prs-only skips notifications API call", func(t *testing.T) {
		runner := &fakeRunner{outputs: map[string][]byte{
			"gh api user":          []byte(`{"login":"octocat"}`),
			"gh api search/issues": []byte(`{"items":[]}`),
		}}
		_, err := (&Client{Runner: runner}).Load(context.Background(), LoadOptions{
			IncludeNotifications: false,
			IncludePRs:           true,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(runner.calls) != 4 {
			t.Fatalf("got %d calls %v, want 4 (user + 3 searches)", len(runner.calls), runner.calls)
		}
		for _, call := range runner.calls {
			if strings.Contains(call, "notifications") {
				t.Fatalf("unexpected notifications call: %s", call)
			}
		}
	})
}
