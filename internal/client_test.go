package internal

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/slack-go/slack"

	"github.com/sivchari/terraform-provider-slack/internal/appmanifest"
)

func TestClientCreateAppManifest(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("failed to parse form: %v", err)
		}
		if got := r.FormValue("token"); got != "config-token" {
			t.Errorf("token = %q, want %q", got, "config-token")
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"ok": true,
			"app_id": "A012345678",
			"credentials": {
				"client_id": "1234567890.1234567890123",
				"client_secret": "abcdefghijklmnopqrstuvwxyz012345",
				"verification_token": "abcdefghijklmnopqrstuvwx",
				"signing_secret": "0123456789abcdef0123456789abcdef"
			},
			"oauth_authorize_url": "https://slack.com/oauth/v2/authorize?client_id=1234567890.1234567890123"
		}`))
	}))
	t.Cleanup(server.Close)

	client := NewClient("bot-token", "", server.URL+"/")

	resp, err := client.CreateAppManifest(context.Background(), &appmanifest.Manifest{
		Manifest: slack.Manifest{Display: slack.Display{Name: "test"}},
	}, "config-token")
	if err != nil {
		t.Errorf("CreateAppManifest() error = %v", err)
		return
	}

	if resp.AppID != "A012345678" {
		t.Errorf("AppID = %q, want %q", resp.AppID, "A012345678")
	}
	if resp.Credentials.ClientSecret != "abcdefghijklmnopqrstuvwxyz012345" {
		t.Errorf("ClientSecret = %q, want %q", resp.Credentials.ClientSecret, "abcdefghijklmnopqrstuvwxyz012345")
	}
	if resp.OAuthAuthorizeURL != "https://slack.com/oauth/v2/authorize?client_id=1234567890.1234567890123" {
		t.Errorf("OAuthAuthorizeURL = %q", resp.OAuthAuthorizeURL)
	}
}

func TestClientCreateAppManifest_Error(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"ok": false,
			"error": "invalid_manifest",
			"errors": [{"message": "name is required", "pointer": "/display_information/name"}]
		}`))
	}))
	t.Cleanup(server.Close)

	client := NewClient("bot-token", "config-token", server.URL+"/")

	_, err := client.CreateAppManifest(context.Background(), &appmanifest.Manifest{}, "")
	if err == nil {
		t.Error("CreateAppManifest() error = nil, want an error")
		return
	}
	if !strings.Contains(err.Error(), "invalid_manifest") ||
		!strings.Contains(err.Error(), "/display_information/name: name is required") {
		t.Errorf("error = %q, want the code and pointer: message details", err.Error())
	}
}

func TestClientUpdateAppManifest(t *testing.T) {
	t.Parallel()

	var gotManifest string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("failed to parse form: %v", err)
		}
		if got := r.FormValue("app_id"); got != "A012345678" {
			t.Errorf("app_id = %q, want %q", got, "A012345678")
		}
		if got := r.FormValue("token"); got != "config-token" {
			t.Errorf("token = %q, want %q", got, "config-token")
		}
		gotManifest = r.FormValue("manifest")

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok": true, "app_id": "A012345678", "permissions_updated": true}`))
	}))
	t.Cleanup(server.Close)

	client := NewClient("bot-token", "config-token", server.URL+"/")

	manifest := appmanifest.Document{
		"display_information": map[string]any{"name": "test"},
		"features": map[string]any{
			"unfurl_domains": []any{"example.com"},
			"bot_user":       map[string]any{"display_name": ""},
		},
		"settings": map[string]any{
			"event_subscriptions": map[string]any{},
			"interactivity":       map[string]any{"is_enabled": false},
		},
		// an unmanaged nested empty object, as a platform app's export has;
		// the document must be sent exactly as given
		"functions": map[string]any{
			"f": map[string]any{
				"output_parameters": map[string]any{"properties": map[string]any{}},
			},
		},
	}

	resp, err := client.UpdateAppManifest(context.Background(), manifest, "", "A012345678")
	if err != nil {
		t.Errorf("UpdateAppManifest() error = %v", err)
		return
	}
	if !resp.PermissionsUpdated {
		t.Error("PermissionsUpdated = false, want true")
	}

	wantBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Errorf("json.Marshal(manifest) error = %v", err)
		return
	}
	if gotManifest != string(wantBytes) {
		t.Errorf("manifest = %s, want %s", gotManifest, wantBytes)
	}
}

func TestClientUpdateAppManifest_Error(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"ok": false,
			"error": "invalid_manifest",
			"errors": [
				{"message": "Event Subscription requires a Request URL", "pointer": "/settings/event_subscriptions"},
				{"message": "Interactivity requires Socket Mode if no Request URL is provided", "pointer": "/settings/interactivity"}
			]
		}`))
	}))
	t.Cleanup(server.Close)

	client := NewClient("bot-token", "config-token", server.URL+"/")

	_, err := client.UpdateAppManifest(context.Background(), appmanifest.Document{
		"display_information": map[string]any{"name": "test"},
	}, "", "A012345678")
	if err == nil {
		t.Error("UpdateAppManifest() error = nil, want an error")
		return
	}
	want := "apps.manifest.update: invalid_manifest\n" +
		"/settings/event_subscriptions: Event Subscription requires a Request URL\n" +
		"/settings/interactivity: Interactivity requires Socket Mode if no Request URL is provided"
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
}

func TestMarshalManifest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		manifest *appmanifest.Manifest
		want     string
	}{
		{
			name: "empty value structs are omitted",
			manifest: &appmanifest.Manifest{Manifest: slack.Manifest{
				Display:  slack.Display{Name: "test"},
				Settings: slack.Settings{SocketModeEnabled: false},
			}},
			want: `{"display_information":{"name":"test"}}`,
		},
		{
			name: "disabled-only interactivity is omitted",
			manifest: &appmanifest.Manifest{Manifest: slack.Manifest{
				Display: slack.Display{Name: "test"},
				Settings: slack.Settings{
					Interactivity: slack.Interactivity{IsEnabled: false},
					EventSubscriptions: slack.EventSubscriptions{
						RequestUrl: "https://example.com/events",
					},
				},
			}},
			want: `{"display_information":{"name":"test"},"settings":{"event_subscriptions":{"request_url":"https://example.com/events"}}}`,
		},
		{
			name: "configured blocks are kept",
			manifest: &appmanifest.Manifest{
				Manifest: slack.Manifest{
					Display: slack.Display{Name: "test"},
					Settings: slack.Settings{
						Interactivity:     slack.Interactivity{IsEnabled: true, RequestUrl: "https://example.com/i"},
						SocketModeEnabled: true,
					},
				},
				Features: appmanifest.Features{
					Features: slack.Features{
						BotUser: slack.BotUser{DisplayName: "bot"},
					},
				},
			},
			want: `{"display_information":{"name":"test"},"features":{"bot_user":{"display_name":"bot"}},` +
				`"settings":{"interactivity":{"is_enabled":true,"request_url":"https://example.com/i"},"socket_mode_enabled":true}}`,
		},
		{
			name: "unfurl domains are sent",
			manifest: &appmanifest.Manifest{
				Manifest: slack.Manifest{Display: slack.Display{Name: "test"}},
				Features: appmanifest.Features{
					UnfurlDomains: []string{"example.com", "example.org"},
				},
			},
			want: `{"display_information":{"name":"test"},"features":{"unfurl_domains":["example.com","example.org"]}}`,
		},
		{
			name: "empty unfurl domains are omitted",
			manifest: &appmanifest.Manifest{
				Manifest: slack.Manifest{Display: slack.Display{Name: "test"}},
				Features: appmanifest.Features{
					UnfurlDomains: []string{},
				},
			},
			want: `{"display_information":{"name":"test"}}`,
		},
		{
			name: "optional scopes are sent",
			manifest: &appmanifest.Manifest{
				Manifest: slack.Manifest{Display: slack.Display{Name: "test"}},
				OAuthConfig: appmanifest.OAuthConfig{
					Scopes: appmanifest.OAuthScopes{
						OAuthScopes:  slack.OAuthScopes{Bot: []string{"chat:write"}, User: []string{"users:read"}},
						BotOptional:  []string{"chat:write"},
						UserOptional: []string{"users:read"},
					},
				},
			},
			want: `{"display_information":{"name":"test"},"oauth_config":{"scopes":{"bot":["chat:write"],"bot_optional":["chat:write"],` +
				`"user":["users:read"],"user_optional":["users:read"]}}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := marshalManifest(tt.manifest)
			if err != nil {
				t.Errorf("marshalManifest() error = %v", err)
				return
			}
			if string(got) != tt.want {
				t.Errorf("marshalManifest() = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestIsZeroManifestObject(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		key  string
		obj  map[string]any
		want bool
	}{
		{
			name: "empty object under any key",
			key:  "app_home",
			obj:  map[string]any{},
			want: true,
		},
		{
			name: "interactivity zero form",
			key:  "interactivity",
			obj:  map[string]any{"is_enabled": false},
			want: true,
		},
		{
			name: "interactivity enabled",
			key:  "interactivity",
			obj:  map[string]any{"is_enabled": true},
			want: false,
		},
		{
			name: "bot_user zero form",
			key:  "bot_user",
			obj:  map[string]any{"display_name": ""},
			want: true,
		},
		{
			name: "bot_user with a name",
			key:  "bot_user",
			obj:  map[string]any{"display_name": "bot"},
			want: false,
		},
		{
			name: "display_information zero form",
			key:  "display_information",
			obj:  map[string]any{"name": ""},
			want: true,
		},
		{
			name: "zero fields under an unrelated key",
			key:  "event_subscriptions",
			obj:  map[string]any{"is_enabled": false},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := isZeroManifestObject(tt.key, tt.obj); got != tt.want {
				t.Errorf("isZeroManifestObject(%q, %v) = %v, want %v", tt.key, tt.obj, got, tt.want)
			}
		})
	}
}

func TestClientExportAppManifest(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("failed to parse form: %v", err)
		}
		if got := r.FormValue("app_id"); got != "A012345678" {
			t.Errorf("app_id = %q, want %q", got, "A012345678")
		}
		if got := r.FormValue("token"); got != "config-token" {
			t.Errorf("token = %q, want %q", got, "config-token")
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"ok": true,
			"manifest": {
				"_metadata": {"major_version": 1, "minor_version": 1},
				"display_information": {"name": "test"},
				"features": {
					"unfurl_domains": ["example.com"],
					"bot_user": {"display_name": "bot", "always_online": false}
				},
				"settings": {"token_rotation_enabled": false}
			}
		}`))
	}))
	t.Cleanup(server.Close)

	client := NewClient("bot-token", "config-token", server.URL+"/")

	doc, err := client.ExportAppManifest(context.Background(), "", "A012345678")
	if err != nil {
		t.Errorf("ExportAppManifest() error = %v", err)
		return
	}

	// Keys outside slack.Manifest must survive: they are what the
	// read-merge-write update relies on.
	metadata, _ := doc["_metadata"].(map[string]any)
	if got := metadata["major_version"]; got != float64(1) {
		t.Errorf("_metadata.major_version = %v, want 1", got)
	}
	features, _ := doc["features"].(map[string]any)
	if _, ok := features["unfurl_domains"]; !ok {
		t.Errorf("features = %v, want unfurl_domains kept", features)
	}
	settings, _ := doc["settings"].(map[string]any)
	if got, ok := settings["token_rotation_enabled"]; !ok || got != false {
		t.Errorf("settings = %v, want token_rotation_enabled kept", settings)
	}
}

func TestClientExportAppManifest_NotFound(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok": false, "error": "app_not_found"}`))
	}))
	t.Cleanup(server.Close)

	client := NewClient("bot-token", "config-token", server.URL+"/")

	_, err := client.ExportAppManifest(context.Background(), "", "A012345678")
	var apiErr *appmanifest.Error
	if !errors.As(err, &apiErr) {
		t.Errorf("ExportAppManifest() error = %v, want *appmanifest.Error", err)
		return
	}
	if apiErr.Code != "app_not_found" {
		t.Errorf("Code = %q, want %q", apiErr.Code, "app_not_found")
	}
	if got := err.Error(); got != "apps.manifest.export: app_not_found" {
		t.Errorf("error = %q, want %q", got, "apps.manifest.export: app_not_found")
	}
}

// rateLimitOnce answers the first request with 429 (Retry-After: 0, so the
// retry waits only the minimum) and every later one with body, counting
// requests. It fails the test unless the retry repeats the first request's
// method and non-empty body.
func rateLimitOnce(t *testing.T, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()

	var (
		requests atomic.Int32
		mu       sync.Mutex
		first    struct{ method, body string }
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("failed to read request body: %v", err)
		}

		mu.Lock()
		defer mu.Unlock()

		if requests.Add(1) == 1 {
			first.method, first.body = r.Method, string(got)
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if len(got) == 0 {
			t.Error("retried request body is empty")
		}
		if r.Method != first.method || string(got) != first.body {
			t.Errorf("retried request = %s %q, want %s %q", r.Method, got, first.method, first.body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)

	return server, &requests
}

func TestClientCreateAppManifest_RetriesAfterRateLimit(t *testing.T) {
	t.Parallel()

	server, requests := rateLimitOnce(t, `{"ok": true, "app_id": "A012345678"}`)
	client := NewClient("bot-token", "config-token", server.URL+"/")

	resp, err := client.CreateAppManifest(context.Background(), &appmanifest.Manifest{Manifest: slack.Manifest{Display: slack.Display{Name: "test"}}}, "")
	if err != nil {
		t.Errorf("CreateAppManifest() error = %v", err)
		return
	}
	if resp.AppID != "A012345678" {
		t.Errorf("AppID = %q, want %q", resp.AppID, "A012345678")
	}
	if got := requests.Load(); got != 2 {
		t.Errorf("requests = %d, want 2", got)
	}
}

func TestNewClient_SlackClientRetriesAfterRateLimit(t *testing.T) {
	t.Parallel()

	server, requests := rateLimitOnce(t, `{"ok": true, "user_id": "U012345678"}`)
	client := NewClient("bot-token", "", server.URL+"/")

	resp, err := client.AuthTestContext(context.Background())
	if err != nil {
		t.Errorf("AuthTestContext() error = %v", err)
		return
	}
	if resp.UserID != "U012345678" {
		t.Errorf("UserID = %q, want %q", resp.UserID, "U012345678")
	}
	if got := requests.Load(); got != 2 {
		t.Errorf("requests = %d, want 2", got)
	}
}

func TestClientAuthTestContext_CachesSuccess(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok": true, "user_id": "UBOT"}`))
	}))
	t.Cleanup(server.Close)

	client := NewClient("bot-token", "", server.URL+"/")

	for range 3 {
		resp, err := client.AuthTestContext(context.Background())
		if err != nil {
			t.Errorf("AuthTestContext() error = %v", err)
			return
		}
		if resp.UserID != "UBOT" {
			t.Errorf("UserID = %q, want %q", resp.UserID, "UBOT")
		}
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("auth.test calls = %d, want 1", got)
	}
}

func TestClientAuthTestContext_DoesNotCacheFailure(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			_, _ = w.Write([]byte(`{"ok": false, "error": "invalid_auth"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok": true, "user_id": "UBOT"}`))
	}))
	t.Cleanup(server.Close)

	client := NewClient("bot-token", "", server.URL+"/")

	if _, err := client.AuthTestContext(context.Background()); err == nil {
		t.Errorf("AuthTestContext() error = nil, want invalid_auth")
		return
	}
	resp, err := client.AuthTestContext(context.Background())
	if err != nil {
		t.Errorf("AuthTestContext() after a failure error = %v", err)
		return
	}
	if resp.UserID != "UBOT" {
		t.Errorf("UserID = %q, want %q", resp.UserID, "UBOT")
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("auth.test calls = %d, want 2", got)
	}
}

// TestNewClient_APIURL guards the two wirings of apiURL: the raw HTTP
// manifest calls and the embedded *slack.Client (slack.OptionAPIURL). If
// either one is dropped, a method still reaches slack.com.
func TestNewClient_APIURL(t *testing.T) {
	t.Parallel()

	var gotPaths []string
	var gotTokens []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("failed to parse form: %v", err)
		}
		gotPaths = append(gotPaths, r.URL.Path)
		gotTokens = append(gotTokens, r.FormValue("token"))

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok": true, "manifest": {"display_information": {"name": "test"}}}`))
	}))
	t.Cleanup(server.Close)

	client := NewClient("bot-token", "config-token", server.URL+"/")

	if _, err := client.ExportAppManifest(context.Background(), "", "A012345678"); err != nil {
		t.Errorf("ExportAppManifest() error = %v", err)
		return
	}
	if _, err := client.DeleteManifestContext(context.Background(), "", "A012345678"); err != nil {
		t.Errorf("DeleteManifestContext() error = %v", err)
		return
	}

	wantPaths := []string{"/apps.manifest.export", "/apps.manifest.delete"}
	if strings.Join(gotPaths, ",") != strings.Join(wantPaths, ",") {
		t.Errorf("paths = %v, want %v", gotPaths, wantPaths)
	}
	wantTokens := []string{"config-token", "config-token"}
	if strings.Join(gotTokens, ",") != strings.Join(wantTokens, ",") {
		t.Errorf("tokens = %v, want %v", gotTokens, wantTokens)
	}
}
