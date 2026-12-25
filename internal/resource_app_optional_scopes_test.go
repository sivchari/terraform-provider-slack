package internal

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/slack-go/slack"
	"go.uber.org/mock/gomock"

	"github.com/sivchari/terraform-provider-slack/internal/appmanifest"
	"github.com/sivchari/terraform-provider-slack/internal/mock"
)

func stringListValue(values ...string) types.List {
	elems := make([]attr.Value, 0, len(values))
	for _, v := range values {
		elems = append(elems, types.StringValue(v))
	}
	return types.ListValueMust(types.StringType, elems)
}

func TestStateFromManifest_OptionalScopes(t *testing.T) {
	t.Parallel()

	null := types.ListNull(types.StringType)
	tests := []struct {
		name   string
		remote []string
		prior  types.List
		want   types.List
	}{
		{name: "not adopted while unset", remote: []string{"users:read"}, prior: null, want: null},
		{name: "remote drift overrides prior", remote: []string{"users:read"}, prior: stringListValue("chat:write"), want: stringListValue("users:read")},
		{name: "explicit empty list is kept", remote: nil, prior: stringListValue(), want: stringListValue()},
		{name: "removed remotely becomes null", remote: nil, prior: stringListValue("users:read"), want: null},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			scopes := []string{"chat:write", "users:read"}
			manifest := &appmanifest.Manifest{
				Manifest: slack.Manifest{Display: slack.Display{Name: "test"}},
				OAuthConfig: appmanifest.OAuthConfig{Scopes: appmanifest.OAuthScopes{
					OAuthScopes:  slack.OAuthScopes{Bot: scopes, User: scopes},
					BotOptional:  tt.remote,
					UserOptional: tt.remote,
				}},
			}
			prior := ResourceAppState{OAuthConfig: &AppOAuthConfig{Scopes: &AppOAuthScopes{
				Bot:          stringListValue(scopes...),
				BotOptional:  tt.prior,
				User:         stringListValue(scopes...),
				UserOptional: tt.prior,
			}}}

			state, diags := stateFromManifest(context.Background(), manifest, prior)
			if diags.HasError() {
				t.Errorf("stateFromManifest() diagnostics: %v", diags)
				return
			}
			if got := state.OAuthConfig.Scopes.BotOptional; !got.Equal(tt.want) {
				t.Errorf("BotOptional = %v, want %v", got, tt.want)
			}
			if got := state.OAuthConfig.Scopes.UserOptional; !got.Equal(tt.want) {
				t.Errorf("UserOptional = %v, want %v", got, tt.want)
			}
		})
	}
}

// checkOptionalScopes fails the way Slack does when an optional scope is not
// also listed in its parent scope list.
func checkOptionalScopes(doc appmanifest.Document) error {
	for _, kind := range []string{"bot", "user"} {
		optional, _ := lookupPath(doc, []string{"oauth_config", "scopes", kind + "_optional"})
		scopes, _ := lookupPath(doc, []string{"oauth_config", "scopes", kind})
		listed := map[any]bool{}
		if list, ok := scopes.([]any); ok {
			for _, scope := range list {
				listed[scope] = true
			}
		}
		list, _ := optional.([]any)
		for _, scope := range list {
			if !listed[scope] {
				return &appmanifest.Error{
					Method: "apps.manifest.update",
					Code:   "invalid_manifest",
					Errors: []slack.ManifestValidationError{{
						Pointer: "/oauth_config/scopes/" + kind + "_optional",
						Message: fmt.Sprintf("Optional scopes `%v` must also be included in %s scopes", scope, kind),
					}},
				}
			}
		}
	}
	return nil
}

// TestAccAppResourceOptionalScopes walks the optional scopes through create,
// change, unset and [] against a fake that stores what it is sent and
// validates it like Slack, and relies on the framework's post-apply plan
// check for no-op plans.
func TestAccAppResourceOptionalScopes(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"bot", "user"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			client := mock.NewMockAPIClient(gomock.NewController(t))

			var remote appmanifest.Document
			client.EXPECT().CreateAppManifest(gomock.Any(), gomock.Any(), "").DoAndReturn(
				func(_ context.Context, manifest *appmanifest.Manifest, _ string) (*appmanifest.CreateResponse, error) {
					doc, err := appmanifest.NewDocument(manifest)
					if err != nil {
						return nil, err
					}
					pruneZeroObjects(doc)
					if err := checkOptionalScopes(doc); err != nil {
						return nil, err
					}
					remote = doc
					return &appmanifest.CreateResponse{AppID: "A012345678"}, nil
				},
			).AnyTimes()
			client.EXPECT().ExportAppManifest(gomock.Any(), "", "A012345678").DoAndReturn(
				func(context.Context, string, string) (appmanifest.Document, error) {
					return remote, nil
				},
			).AnyTimes()
			client.EXPECT().UpdateAppManifest(gomock.Any(), gomock.Any(), "", "A012345678").DoAndReturn(
				func(_ context.Context, manifest appmanifest.Document, _, _ string) (*slack.UpdateManifestResponse, error) {
					if err := checkOptionalScopes(manifest); err != nil {
						return nil, err
					}
					remote = manifest
					return &slack.UpdateManifestResponse{}, nil
				},
			).AnyTimes()
			client.EXPECT().DeleteManifestContext(gomock.Any(), "", "A012345678").Return(&slack.SlackResponse{Ok: true}, nil).AnyTimes()

			remoteOptional := func(want ...any) resource.TestCheckFunc {
				return func(*terraform.State) error {
					got, ok := lookupPath(remote, []string{"oauth_config", "scopes", kind + "_optional"})
					if len(want) == 0 {
						if ok {
							return fmt.Errorf("remote %s_optional = %v, want it absent", kind, got)
						}
						return nil
					}
					if !reflect.DeepEqual(got, want) {
						return fmt.Errorf("remote %s_optional = %v, want %v", kind, got, want)
					}
					return nil
				}
			}
			attribute := "oauth_config.scopes." + kind + "_optional"
			config := func(scopes, optional string) string {
				if optional != "" {
					optional = fmt.Sprintf("%s_optional = %s", kind, optional)
				}
				return providerConfig + fmt.Sprintf(`
resource "slack_app" "test" {
	display_information = {
		name = "test"
	}
	oauth_config = {
		scopes = {
			%s = %s
			%s
		}
	}
}`, kind, scopes, optional)
			}

			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: protoV6ProviderFactories(client),
				Steps: []resource.TestStep{
					{
						Config: config(`["chat:write", "files:read", "users:read"]`, `["files:read", "users:read"]`),
						Check: resource.ComposeAggregateTestCheckFunc(
							resource.TestCheckResourceAttr("slack_app.test", attribute+".#", "2"),
							remoteOptional("files:read", "users:read"),
						),
					},
					{
						Config: config(`["chat:write", "files:read", "users:read"]`, `["users:read"]`),
						Check: resource.ComposeAggregateTestCheckFunc(
							resource.TestCheckResourceAttr("slack_app.test", attribute+".#", "1"),
							remoteOptional("users:read"),
						),
					},
					{
						// Removing the attribute stops managing the optional
						// scopes: they stay on the app without a diff.
						Config: config(`["chat:write", "files:read", "users:read"]`, ""),
						Check: resource.ComposeAggregateTestCheckFunc(
							resource.TestCheckNoResourceAttr("slack_app.test", attribute),
							remoteOptional("users:read"),
						),
					},
					{
						// [] makes every scope required again.
						Config: config(`["chat:write", "files:read", "users:read"]`, `[]`),
						Check: resource.ComposeAggregateTestCheckFunc(
							resource.TestCheckResourceAttr("slack_app.test", attribute+".#", "0"),
							remoteOptional(),
						),
					},
					{
						Config: config(`["chat:write", "files:read", "users:read"]`, `["files:read", "users:read"]`),
						Check:  remoteOptional("files:read", "users:read"),
					},
					{
						// While unset, an optional scope goes away together
						// with the scope itself; Slack rejects it otherwise.
						Config: config(`["chat:write", "files:read"]`, ""),
						Check:  remoteOptional("files:read"),
					},
					{
						Config: config(`["chat:write"]`, ""),
						Check:  remoteOptional(),
					},
				},
			})
		})
	}
}
