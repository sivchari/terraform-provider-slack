package internal

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/slack-go/slack"

	"github.com/sivchari/terraform-provider-slack/internal/appmanifest"
)

// managedManifestPathsOnce derives the managed paths from the static schema
// once, instead of rebuilding the schema on every Update.
var managedManifestPathsOnce = sync.OnceValue(func() [][]string {
	var res resource.SchemaResponse
	(&ResourceApp{}).Schema(context.Background(), resource.SchemaRequest{}, &res)
	return managedManifestPaths(res.Schema.Attributes)
})

var (
	_ resource.Resource                = &ResourceApp{}
	_ resource.ResourceWithImportState = &ResourceApp{}
	_ resource.ResourceWithConfigure   = &ResourceApp{}
)

type ResourceApp struct {
	client APIClient
}

type ResourceAppState struct {
	ID                 types.String           `tfsdk:"id"`
	ClientID           types.String           `tfsdk:"client_id"`
	ClientSecret       types.String           `tfsdk:"client_secret"`
	VerificationToken  types.String           `tfsdk:"verification_token"`
	SigningSecret      types.String           `tfsdk:"signing_secret"`
	OAuthAuthorizeURL  types.String           `tfsdk:"oauth_authorize_url"`
	DisplayInformation *AppDisplayInformation `tfsdk:"display_information"`
	Features           *AppFeatures           `tfsdk:"features"`
	OAuthConfig        *AppOAuthConfig        `tfsdk:"oauth_config"`
	Settings           *AppSettings           `tfsdk:"settings"`
}

type AppDisplayInformation struct {
	Name            types.String `tfsdk:"name"`
	Description     types.String `tfsdk:"description"`
	LongDescription types.String `tfsdk:"long_description"`
	BackgroundColor types.String `tfsdk:"background_color"`
}

type AppFeatures struct {
	AppHome       *AppHome          `tfsdk:"app_home"`
	BotUser       *AppBotUser       `tfsdk:"bot_user"`
	Shortcuts     []AppShortcut     `tfsdk:"shortcuts"`
	SlashCommands []AppSlashCommand `tfsdk:"slash_commands"`
	WorkflowSteps []AppWorkflowStep `tfsdk:"workflow_steps"`
	UnfurlDomains types.List        `tfsdk:"unfurl_domains"`
}

type AppHome struct {
	HomeTabEnabled             types.Bool `tfsdk:"home_tab_enabled"`
	MessagesTabEnabled         types.Bool `tfsdk:"messages_tab_enabled"`
	MessagesTabReadOnlyEnabled types.Bool `tfsdk:"messages_tab_read_only_enabled"`
}

type AppBotUser struct {
	DisplayName  types.String `tfsdk:"display_name"`
	AlwaysOnline types.Bool   `tfsdk:"always_online"`
}

type AppShortcut struct {
	Name        types.String `tfsdk:"name"`
	CallbackID  types.String `tfsdk:"callback_id"`
	Description types.String `tfsdk:"description"`
	Type        types.String `tfsdk:"type"`
}

type AppSlashCommand struct {
	Command      types.String `tfsdk:"command"`
	Description  types.String `tfsdk:"description"`
	ShouldEscape types.Bool   `tfsdk:"should_escape"`
	URL          types.String `tfsdk:"url"`
	UsageHint    types.String `tfsdk:"usage_hint"`
}

type AppWorkflowStep struct {
	Name       types.String `tfsdk:"name"`
	CallbackID types.String `tfsdk:"callback_id"`
}

type AppOAuthConfig struct {
	RedirectURLs types.List      `tfsdk:"redirect_urls"`
	Scopes       *AppOAuthScopes `tfsdk:"scopes"`
}

type AppOAuthScopes struct {
	Bot          types.List `tfsdk:"bot"`
	BotOptional  types.List `tfsdk:"bot_optional"`
	User         types.List `tfsdk:"user"`
	UserOptional types.List `tfsdk:"user_optional"`
}

type AppSettings struct {
	AllowedIPAddressRanges types.List             `tfsdk:"allowed_ip_address_ranges"`
	EventSubscriptions     *AppEventSubscriptions `tfsdk:"event_subscriptions"`
	Interactivity          *AppInteractivity      `tfsdk:"interactivity"`
	OrgDeployEnabled       types.Bool             `tfsdk:"org_deploy_enabled"`
	SocketModeEnabled      types.Bool             `tfsdk:"socket_mode_enabled"`
}

type AppEventSubscriptions struct {
	RequestURL types.String `tfsdk:"request_url"`
	BotEvents  types.List   `tfsdk:"bot_events"`
	UserEvents types.List   `tfsdk:"user_events"`
}

type AppInteractivity struct {
	IsEnabled             types.Bool   `tfsdk:"is_enabled"`
	RequestURL            types.String `tfsdk:"request_url"`
	MessageMenuOptionsURL types.String `tfsdk:"message_menu_options_url"`
}

func NewResourceApp() resource.Resource {
	return &ResourceApp{}
}

func (r *ResourceApp) Metadata(_ context.Context, req resource.MetadataRequest, res *resource.MetadataResponse) {
	res.TypeName = fmt.Sprintf("%s_app", req.ProviderTypeName)
}

func (r *ResourceApp) Schema(_ context.Context, _ resource.SchemaRequest, res *resource.SchemaResponse) {
	stringList := schema.ListAttribute{
		Optional:    true,
		ElementType: types.StringType,
	}
	optionalScopes := func(kind string) schema.ListAttribute {
		return schema.ListAttribute{
			Optional:    true,
			ElementType: types.StringType,
			MarkdownDescription: fmt.Sprintf("Scopes in `%[1]s` that users can decline when they install the app "+
				"(`oauth_config.scopes.%[1]s_optional`). Slack requires every scope listed here to be in `%[1]s` too. "+
				"Leaving the attribute unset (null) leaves the app's optional scopes untouched, including ones set in "+
				"the app settings, except that a scope no longer in `%[1]s` stops being optional as well. "+
				"Set it to `[]` to make every scope required.", kind),
		}
	}

	res.Schema = schema.Schema{
		MarkdownDescription: "Manages a Slack app through its app manifest.\n\n" +
			"Existing apps can be imported with their app ID (for example\n" +
			"`terraform import slack_app.example A0123456789`). The credential\n" +
			"attributes (`client_id`, `client_secret`, `verification_token`,\n" +
			"`signing_secret`, `oauth_authorize_url`) are only returned by\n" +
			"`apps.manifest.create` and cannot be recovered afterwards, so they stay\n" +
			"null for imported apps.\n\n" +
			"Updates go through `apps.manifest.update`, which replaces the whole\n" +
			"manifest. The provider therefore exports the current manifest first and\n" +
			"only overlays the fields in this schema, so manifest fields it does not\n" +
			"model (for example `functions` or\n" +
			"`settings.token_rotation_enabled`) are kept as they are. Such fields\n" +
			"cannot be changed or removed through Terraform.\n\n" +
			"Destroying the resource permanently deletes the app through\n" +
			"`apps.manifest.delete` and succeeds if the app is already gone. When an\n" +
			"update changes the OAuth scopes, the app must be reinstalled in each\n" +
			"workspace before the new scopes take effect, and the provider warns\n" +
			"about it. Slack validates the manifest on create and update, not at\n" +
			"plan time, because a plan may run with a read-only proxy that cannot\n" +
			"call the write-scoped `apps.manifest.validate`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				PlanModifiers: []planmodifier.String{createOnlyString()},
			},
			"client_id": schema.StringAttribute{
				Computed:      true,
				PlanModifiers: []planmodifier.String{createOnlyString()},
			},
			"client_secret": schema.StringAttribute{
				Computed:      true,
				Sensitive:     true,
				PlanModifiers: []planmodifier.String{createOnlyString()},
			},
			"verification_token": schema.StringAttribute{
				Computed:      true,
				Sensitive:     true,
				PlanModifiers: []planmodifier.String{createOnlyString()},
			},
			"signing_secret": schema.StringAttribute{
				Computed:      true,
				Sensitive:     true,
				PlanModifiers: []planmodifier.String{createOnlyString()},
			},
			"oauth_authorize_url": schema.StringAttribute{
				Computed:      true,
				PlanModifiers: []planmodifier.String{createOnlyString()},
			},
			"display_information": schema.SingleNestedAttribute{
				Required: true,
				Attributes: map[string]schema.Attribute{
					"name": schema.StringAttribute{
						Required: true,
					},
					"description": schema.StringAttribute{
						Optional: true,
					},
					"long_description": schema.StringAttribute{
						Optional: true,
					},
					"background_color": schema.StringAttribute{
						Optional: true,
					},
				},
			},
			"features": schema.SingleNestedAttribute{
				Optional: true,
				Attributes: map[string]schema.Attribute{
					"app_home": schema.SingleNestedAttribute{
						Optional: true,
						Attributes: map[string]schema.Attribute{
							"home_tab_enabled": schema.BoolAttribute{
								Optional: true,
							},
							"messages_tab_enabled": schema.BoolAttribute{
								Optional: true,
							},
							"messages_tab_read_only_enabled": schema.BoolAttribute{
								Optional: true,
							},
						},
					},
					"bot_user": schema.SingleNestedAttribute{
						Optional: true,
						Attributes: map[string]schema.Attribute{
							"display_name": schema.StringAttribute{
								Required: true,
							},
							"always_online": schema.BoolAttribute{
								Optional: true,
							},
						},
					},
					"shortcuts": schema.ListNestedAttribute{
						Optional: true,
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"name": schema.StringAttribute{
									Required: true,
								},
								"callback_id": schema.StringAttribute{
									Required: true,
								},
								"description": schema.StringAttribute{
									Required: true,
								},
								"type": schema.StringAttribute{
									Required: true,
								},
							},
						},
					},
					"slash_commands": schema.ListNestedAttribute{
						Optional: true,
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"command": schema.StringAttribute{
									Required: true,
								},
								"description": schema.StringAttribute{
									Required: true,
								},
								"should_escape": schema.BoolAttribute{
									Optional: true,
								},
								"url": schema.StringAttribute{
									Optional: true,
								},
								"usage_hint": schema.StringAttribute{
									Optional: true,
								},
							},
						},
					},
					"unfurl_domains": schema.ListAttribute{
						Optional:    true,
						ElementType: types.StringType,
						MarkdownDescription: "Domains whose links the app unfurls (`features.unfurl_domains`, " +
							"\"App unfurl domains\" under Event Subscriptions). Slack accepts up to 5 domains " +
							"without a protocol, path or query string. Leaving the attribute unset (null) leaves " +
							"the app's unfurl domains untouched, including ones set in the app settings; " +
							"removing it from the configuration stops managing them without removing them. " +
							"Set it to `[]` to remove every unfurl domain.",
					},
					"workflow_steps": schema.ListNestedAttribute{
						Optional: true,
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"name": schema.StringAttribute{
									Required: true,
								},
								"callback_id": schema.StringAttribute{
									Required: true,
								},
							},
						},
					},
				},
			},
			"oauth_config": schema.SingleNestedAttribute{
				Optional: true,
				Attributes: map[string]schema.Attribute{
					"redirect_urls": stringList,
					"scopes": schema.SingleNestedAttribute{
						Optional: true,
						Attributes: map[string]schema.Attribute{
							"bot":           stringList,
							"bot_optional":  optionalScopes("bot"),
							"user":          stringList,
							"user_optional": optionalScopes("user"),
						},
					},
				},
			},
			"settings": schema.SingleNestedAttribute{
				Optional: true,
				Attributes: map[string]schema.Attribute{
					"allowed_ip_address_ranges": stringList,
					"event_subscriptions": schema.SingleNestedAttribute{
						Optional: true,
						Attributes: map[string]schema.Attribute{
							"request_url": schema.StringAttribute{
								Optional: true,
							},
							"bot_events":  stringList,
							"user_events": stringList,
						},
					},
					"interactivity": schema.SingleNestedAttribute{
						Optional: true,
						Attributes: map[string]schema.Attribute{
							"is_enabled": schema.BoolAttribute{
								Required: true,
							},
							"request_url": schema.StringAttribute{
								Optional: true,
							},
							"message_menu_options_url": schema.StringAttribute{
								Optional: true,
							},
						},
					},
					"org_deploy_enabled": schema.BoolAttribute{
						Optional: true,
					},
					"socket_mode_enabled": schema.BoolAttribute{
						Optional: true,
					},
				},
			},
		},
	}
}

func (r *ResourceApp) Configure(ctx context.Context, req resource.ConfigureRequest, res *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.client = req.ProviderData.(APIClient)
}

func (r *ResourceApp) Create(ctx context.Context, req resource.CreateRequest, res *resource.CreateResponse) {
	var plan ResourceAppState
	diags := req.Plan.Get(ctx, &plan)
	res.Diagnostics.Append(diags...)
	if res.Diagnostics.HasError() {
		return
	}

	manifest, diags := manifestFromState(ctx, plan)
	res.Diagnostics.Append(diags...)
	if res.Diagnostics.HasError() {
		return
	}

	created, err := r.client.CreateAppManifest(ctx, manifest, "")
	if err != nil {
		res.Diagnostics.AddError("failed to create app", err.Error())
		return
	}

	state := plan
	state.ID = types.StringValue(created.AppID)
	state.ClientID = types.StringValue(created.Credentials.ClientID)
	state.ClientSecret = types.StringValue(created.Credentials.ClientSecret)
	state.VerificationToken = types.StringValue(created.Credentials.VerificationToken)
	state.SigningSecret = types.StringValue(created.Credentials.SigningSecret)
	state.OAuthAuthorizeURL = types.StringValue(created.OAuthAuthorizeURL)

	diags = res.State.Set(ctx, &state)
	res.Diagnostics.Append(diags...)
}

func (r *ResourceApp) Read(ctx context.Context, req resource.ReadRequest, res *resource.ReadResponse) {
	var state ResourceAppState
	diags := req.State.Get(ctx, &state)
	res.Diagnostics.Append(diags...)
	if res.Diagnostics.HasError() {
		return
	}

	doc, err := r.client.ExportAppManifest(ctx, "", state.ID.ValueString())
	if err != nil {
		if isAppNotFound(err) {
			res.State.RemoveResource(ctx)
			return
		}
		res.Diagnostics.AddError("failed to export app manifest", err.Error())
		return
	}
	manifest, err := doc.Manifest()
	if err != nil {
		res.Diagnostics.AddError("failed to decode app manifest", err.Error())
		return
	}

	newState, diags := stateFromManifest(ctx, manifest, state)
	res.Diagnostics.Append(diags...)
	if res.Diagnostics.HasError() {
		return
	}
	diags = res.State.Set(ctx, &newState)
	res.Diagnostics.Append(diags...)
}

const errCodeAppNotFound = "app_not_found"

// isAppNotFound reports whether err is Slack's app_not_found. Export goes
// through the provider's HTTP client and delete through slack-go, so the code
// arrives as *appmanifest.Error or slack.SlackErrorResponse respectively.
func isAppNotFound(err error) bool {
	var apiErr *appmanifest.Error
	if errors.As(err, &apiErr) {
		return apiErr.Code == errCodeAppNotFound
	}
	var slackErr slack.SlackErrorResponse
	if errors.As(err, &slackErr) {
		return slackErr.Err == errCodeAppNotFound
	}
	return false
}

// addAppNotFoundError reports that Slack no longer knows the app while the
// provider was doing during.
func addAppNotFoundError(diags *diag.Diagnostics, appID, during string) {
	diags.AddError(
		"app not found",
		fmt.Sprintf(
			"Slack returned app_not_found for app %s while %s; "+
				"the app may have been deleted outside Terraform. Run terraform plan again to recreate it.",
			appID, during,
		),
	)
}

func (r *ResourceApp) Update(ctx context.Context, req resource.UpdateRequest, res *resource.UpdateResponse) {
	var plan ResourceAppState
	diags := req.Plan.Get(ctx, &plan)
	res.Diagnostics.Append(diags...)
	if res.Diagnostics.HasError() {
		return
	}

	// The app ID must come from state: computed attributes without a plan
	// modifier are unknown in the plan, and an unknown types.String yields ""
	// which Slack rejects with invalid_arguments.
	var state ResourceAppState
	diags = req.State.Get(ctx, &state)
	res.Diagnostics.Append(diags...)
	if res.Diagnostics.HasError() {
		return
	}

	// apps.manifest.update replaces the whole manifest, so the planned
	// values are overlaid onto the exported manifest and only the fields the
	// schema manages change; everything else (Agents & AI Apps, token
	// rotation, functions, ...) is sent back as exported.
	current, err := r.client.ExportAppManifest(ctx, "", state.ID.ValueString())
	if err != nil {
		if isAppNotFound(err) {
			res.Diagnostics.AddError(
				"app not found",
				fmt.Sprintf(
					"Slack returned app_not_found for app %s while exporting its manifest before the update; "+
						"the app may have been deleted outside Terraform. Run terraform plan again to recreate it.",
					state.ID.ValueString(),
				),
			)
			return
		}
		res.Diagnostics.AddError("failed to export app manifest", err.Error())
		return
	}

	manifest, diags := manifestFromState(ctx, plan)
	res.Diagnostics.Append(diags...)
	if res.Diagnostics.HasError() {
		return
	}
	planned, err := appmanifest.NewDocument(manifest)
	if err != nil {
		res.Diagnostics.AddError("failed to encode app manifest", err.Error())
		return
	}
	// planned comes from the plan, so it is safe to prune as a whole; current
	// comes from Slack and is only cleaned up along the managed paths.
	pruneZeroObjects(planned)

	merged := mergeManifest(current, planned, managedPathsForPlan(plan))
	dropDanglingOptionalScopes(merged, plan)

	updated, err := r.client.UpdateAppManifest(ctx, merged, "", state.ID.ValueString())
	if err != nil {
		if isAppNotFound(err) {
			addAppNotFoundError(&res.Diagnostics, state.ID.ValueString(), "updating it")
			return
		}
		res.Diagnostics.AddError("failed to update app", err.Error())
		return
	}
	if updated != nil && updated.PermissionsUpdated {
		res.Diagnostics.AddWarning(
			"App permissions changed",
			fmt.Sprintf(
				"The OAuth scopes of app %s (%s) changed. The app must be reinstalled in each workspace "+
					"before the new scopes take effect.",
				plan.DisplayInformation.Name.ValueString(), state.ID.ValueString(),
			),
		)
	}

	plan.ID = state.ID
	diags = res.State.Set(ctx, &plan)
	res.Diagnostics.Append(diags...)
}

func (r *ResourceApp) Delete(ctx context.Context, req resource.DeleteRequest, res *resource.DeleteResponse) {
	var state ResourceAppState
	diags := req.State.Get(ctx, &state)
	res.Diagnostics.Append(diags...)
	if res.Diagnostics.HasError() {
		return
	}

	if _, err := r.client.DeleteManifestContext(ctx, "", state.ID.ValueString()); err != nil {
		if isAppNotFound(err) {
			res.Diagnostics.AddWarning(
				"App not found during destroy",
				fmt.Sprintf(
					"Slack did not find app %s through apps.manifest.delete, so it was removed from state "+
						"without being deleted. This also happens when the configuration token cannot see the app "+
						"(different owner or workspace).",
					state.ID.ValueString(),
				),
			)
			return
		}
		res.Diagnostics.AddError("failed to delete app", err.Error())
	}
}

func (r *ResourceApp) ImportState(ctx context.Context, req resource.ImportStateRequest, res *resource.ImportStateResponse) {
	doc, err := r.client.ExportAppManifest(ctx, "", req.ID)
	if err != nil {
		res.Diagnostics.AddError("failed to export app manifest", err.Error())
		return
	}
	manifest, err := doc.Manifest()
	if err != nil {
		res.Diagnostics.AddError("failed to decode app manifest", err.Error())
		return
	}

	state, diags := stateFromManifest(ctx, manifest, ResourceAppState{ID: types.StringValue(req.ID)})
	res.Diagnostics.Append(diags...)
	if res.Diagnostics.HasError() {
		return
	}
	// credentials are only returned by apps.manifest.create and cannot be
	// recovered through import
	state.ClientID = types.StringNull()
	state.ClientSecret = types.StringNull()
	state.VerificationToken = types.StringNull()
	state.SigningSecret = types.StringNull()
	state.OAuthAuthorizeURL = types.StringNull()

	diags = res.State.Set(ctx, &state)
	res.Diagnostics.Append(diags...)
}

// unfurlDomainsPath is the manifest path of features.unfurl_domains.
var unfurlDomainsPath = []string{"features", "unfurl_domains"}

// The manifest paths of the scope lists and their optional subsets.
var (
	botScopesPath          = []string{"oauth_config", "scopes", "bot"}
	botOptionalScopesPath  = []string{"oauth_config", "scopes", "bot_optional"}
	userScopesPath         = []string{"oauth_config", "scopes", "user"}
	userOptionalScopesPath = []string{"oauth_config", "scopes", "user_optional"}
)

// managedPathsForPlan returns the managed paths Update overlays for plan.
// features.unfurl_domains and the optional scopes are only managed while
// they are set: unlike the other optional attributes, a null value leaves the
// exported one in place, so values added in the app settings survive an
// update of an app whose configuration predates the attribute. An explicit []
// is set and stays managed, which removes every element.
func managedPathsForPlan(plan ResourceAppState) [][]string {
	var unset [][]string
	if plan.Features == nil || plan.Features.UnfurlDomains.IsNull() {
		unset = append(unset, unfurlDomainsPath)
	}
	var scopes AppOAuthScopes
	if plan.OAuthConfig != nil && plan.OAuthConfig.Scopes != nil {
		scopes = *plan.OAuthConfig.Scopes
	}
	if scopes.BotOptional.IsNull() {
		unset = append(unset, botOptionalScopesPath)
	}
	if scopes.UserOptional.IsNull() {
		unset = append(unset, userOptionalScopesPath)
	}

	return slices.DeleteFunc(slices.Clone(managedManifestPathsOnce()), func(path []string) bool {
		return slices.ContainsFunc(unset, func(p []string) bool { return slices.Equal(p, path) })
	})
}

// dropDanglingOptionalScopes removes, from the optional scope lists plan
// leaves unset, the scopes that are no longer in the parent list. Those lists
// are sent back as exported, and Slack rejects the whole manifest when an
// optional scope is not in its parent list, so removing a scope that is
// optional on the app would otherwise fail. Lists set in plan are left to
// Slack's validation. It modifies manifest.
func dropDanglingOptionalScopes(manifest appmanifest.Document, plan ResourceAppState) {
	managed := managedPathsForPlan(plan)
	for _, paths := range []struct{ scopes, optional []string }{
		{scopes: botScopesPath, optional: botOptionalScopesPath},
		{scopes: userScopesPath, optional: userOptionalScopesPath},
	} {
		if slices.ContainsFunc(managed, func(path []string) bool { return slices.Equal(path, paths.optional) }) {
			continue
		}
		value, _ := lookupPath(manifest, paths.optional)
		optional, ok := value.([]any)
		if !ok {
			continue
		}
		value, _ = lookupPath(manifest, paths.scopes)
		scopes, _ := value.([]any)
		kept := slices.DeleteFunc(slices.Clone(optional), func(scope any) bool {
			return !slices.Contains(scopes, scope)
		})
		if len(kept) > 0 {
			setPath(manifest, paths.optional, kept)
			continue
		}
		deletePath(manifest, paths.optional)
		pruneManagedAncestors(manifest, paths.optional)
	}
}

func manifestFromState(ctx context.Context, state ResourceAppState) (*appmanifest.Manifest, diag.Diagnostics) {
	var diags diag.Diagnostics

	manifest := &appmanifest.Manifest{
		Manifest: slack.Manifest{
			Display: slack.Display{
				Name:            state.DisplayInformation.Name.ValueString(),
				Description:     state.DisplayInformation.Description.ValueString(),
				LongDescription: state.DisplayInformation.LongDescription.ValueString(),
				BackgroundColor: state.DisplayInformation.BackgroundColor.ValueString(),
			},
		},
	}

	if state.Features != nil {
		unfurlDomains, d := stringsFromList(ctx, state.Features.UnfurlDomains)
		diags.Append(d...)
		manifest.Features = appmanifest.Features{
			Features: slack.Features{
				Shortcuts:     shortcutsFromState(state.Features.Shortcuts),
				SlashCommands: slashCommandsFromState(state.Features.SlashCommands),
				WorkflowSteps: workflowStepsFromState(state.Features.WorkflowSteps),
			},
			UnfurlDomains: unfurlDomains,
		}
		if state.Features.AppHome != nil {
			manifest.Features.AppHome = slack.AppHome{
				HomeTabEnabled:             state.Features.AppHome.HomeTabEnabled.ValueBool(),
				MessagesTabEnabled:         state.Features.AppHome.MessagesTabEnabled.ValueBool(),
				MessagesTabReadOnlyEnabled: state.Features.AppHome.MessagesTabReadOnlyEnabled.ValueBool(),
			}
		}
		if state.Features.BotUser != nil {
			manifest.Features.BotUser = slack.BotUser{
				DisplayName:  state.Features.BotUser.DisplayName.ValueString(),
				AlwaysOnline: state.Features.BotUser.AlwaysOnline.ValueBool(),
			}
		}
	}

	if state.OAuthConfig != nil {
		redirectURLs, d := stringsFromList(ctx, state.OAuthConfig.RedirectURLs)
		diags.Append(d...)
		manifest.OAuthConfig.RedirectUrls = redirectURLs
		if state.OAuthConfig.Scopes != nil {
			bot, d := stringsFromList(ctx, state.OAuthConfig.Scopes.Bot)
			diags.Append(d...)
			user, d := stringsFromList(ctx, state.OAuthConfig.Scopes.User)
			diags.Append(d...)
			botOptional, d := stringsFromList(ctx, state.OAuthConfig.Scopes.BotOptional)
			diags.Append(d...)
			userOptional, d := stringsFromList(ctx, state.OAuthConfig.Scopes.UserOptional)
			diags.Append(d...)
			manifest.OAuthConfig.Scopes = appmanifest.OAuthScopes{
				OAuthScopes:  slack.OAuthScopes{Bot: bot, User: user},
				BotOptional:  botOptional,
				UserOptional: userOptional,
			}
		}
	}

	if state.Settings != nil {
		allowedIPs, d := stringsFromList(ctx, state.Settings.AllowedIPAddressRanges)
		diags.Append(d...)
		manifest.Settings.AllowedIPAddressRanges = allowedIPs
		manifest.Settings.OrgDeployEnabled = state.Settings.OrgDeployEnabled.ValueBool()
		manifest.Settings.SocketModeEnabled = state.Settings.SocketModeEnabled.ValueBool()
		if state.Settings.EventSubscriptions != nil {
			botEvents, d := stringsFromList(ctx, state.Settings.EventSubscriptions.BotEvents)
			diags.Append(d...)
			userEvents, d := stringsFromList(ctx, state.Settings.EventSubscriptions.UserEvents)
			diags.Append(d...)
			manifest.Settings.EventSubscriptions = slack.EventSubscriptions{
				RequestUrl: state.Settings.EventSubscriptions.RequestURL.ValueString(),
				BotEvents:  botEvents,
				UserEvents: userEvents,
			}
		}
		if state.Settings.Interactivity != nil {
			manifest.Settings.Interactivity = slack.Interactivity{
				IsEnabled:             state.Settings.Interactivity.IsEnabled.ValueBool(),
				RequestUrl:            state.Settings.Interactivity.RequestURL.ValueString(),
				MessageMenuOptionsUrl: state.Settings.Interactivity.MessageMenuOptionsURL.ValueString(),
			}
		}
	}

	return manifest, diags
}

// stateFromManifest maps an exported manifest onto state. Zero values from
// the manifest (Slack omits unset fields, which decode to "" / false / empty)
// are normalized against the prior state: they stay null when the prior value
// was null or absent, and keep the prior's explicit zero form ("" / false)
// otherwise. Without this, a config that omits an optional attribute would
// show a permanent diff against the refreshed state.
//
// features.unfurl_domains and the optional scopes are the exception: they are
// only read back while the prior value is set (see managedPathsForPlan). A
// null prior means the attribute is not managed, so the remote value is not
// adopted into state and an unset attribute never shows a diff.
func stateFromManifest(ctx context.Context, manifest *appmanifest.Manifest, existing ResourceAppState) (ResourceAppState, diag.Diagnostics) {
	var diags diag.Diagnostics

	state := existing

	priorDisplay := existing.DisplayInformation
	if priorDisplay == nil {
		priorDisplay = &AppDisplayInformation{}
	}
	state.DisplayInformation = &AppDisplayInformation{
		Name:            types.StringValue(manifest.Display.Name),
		Description:     normString(manifest.Display.Description, priorDisplay.Description),
		LongDescription: normString(manifest.Display.LongDescription, priorDisplay.LongDescription),
		BackgroundColor: normString(manifest.Display.BackgroundColor, priorDisplay.BackgroundColor),
	}

	priorFeatures := existing.Features
	pf := priorFeatures
	if pf == nil {
		pf = &AppFeatures{}
	}
	features := &AppFeatures{
		Shortcuts:     shortcutsToState(manifest.Features.Shortcuts, pf.Shortcuts),
		SlashCommands: slashCommandsToState(manifest.Features.SlashCommands, pf.SlashCommands),
		WorkflowSteps: workflowStepsToState(manifest.Features.WorkflowSteps, pf.WorkflowSteps),
	}
	unfurlDomains, d := normManagedList(ctx, manifest.Features.UnfurlDomains, pf.UnfurlDomains)
	diags.Append(d...)
	features.UnfurlDomains = unfurlDomains
	if !isZeroAppHome(manifest.Features.AppHome) || pf.AppHome != nil {
		priorAppHome := pf.AppHome
		if priorAppHome == nil {
			priorAppHome = &AppHome{}
		}
		features.AppHome = &AppHome{
			HomeTabEnabled:             normBool(manifest.Features.AppHome.HomeTabEnabled, priorAppHome.HomeTabEnabled),
			MessagesTabEnabled:         normBool(manifest.Features.AppHome.MessagesTabEnabled, priorAppHome.MessagesTabEnabled),
			MessagesTabReadOnlyEnabled: normBool(manifest.Features.AppHome.MessagesTabReadOnlyEnabled, priorAppHome.MessagesTabReadOnlyEnabled),
		}
	}
	if !isZeroBotUser(manifest.Features.BotUser) || pf.BotUser != nil {
		priorBotUser := pf.BotUser
		if priorBotUser == nil {
			priorBotUser = &AppBotUser{}
		}
		features.BotUser = &AppBotUser{
			DisplayName:  types.StringValue(manifest.Features.BotUser.DisplayName),
			AlwaysOnline: normBool(manifest.Features.BotUser.AlwaysOnline, priorBotUser.AlwaysOnline),
		}
	}
	// unfurl_domains is null whenever priorFeatures is nil, so it never
	// brings the features object into state on its own.
	if priorFeatures == nil && features.AppHome == nil && features.BotUser == nil &&
		features.Shortcuts == nil && features.SlashCommands == nil && features.WorkflowSteps == nil {
		state.Features = nil
	} else {
		state.Features = features
	}

	priorOAuth := existing.OAuthConfig
	if len(manifest.OAuthConfig.RedirectUrls) == 0 && isZeroOAuthScopes(manifest.OAuthConfig.Scopes) && priorOAuth == nil {
		state.OAuthConfig = nil
	} else {
		po := priorOAuth
		if po == nil {
			po = &AppOAuthConfig{}
		}
		redirectURLs, d := normList(ctx, manifest.OAuthConfig.RedirectUrls, po.RedirectURLs)
		diags.Append(d...)
		oauthConfig := &AppOAuthConfig{RedirectURLs: redirectURLs}
		if !isZeroOAuthScopes(manifest.OAuthConfig.Scopes) || po.Scopes != nil {
			priorScopes := po.Scopes
			if priorScopes == nil {
				priorScopes = &AppOAuthScopes{}
			}
			bot, d := normList(ctx, manifest.OAuthConfig.Scopes.Bot, priorScopes.Bot)
			diags.Append(d...)
			user, d := normList(ctx, manifest.OAuthConfig.Scopes.User, priorScopes.User)
			diags.Append(d...)
			botOptional, d := normManagedList(ctx, manifest.OAuthConfig.Scopes.BotOptional, priorScopes.BotOptional)
			diags.Append(d...)
			userOptional, d := normManagedList(ctx, manifest.OAuthConfig.Scopes.UserOptional, priorScopes.UserOptional)
			diags.Append(d...)
			oauthConfig.Scopes = &AppOAuthScopes{Bot: bot, BotOptional: botOptional, User: user, UserOptional: userOptional}
		}
		state.OAuthConfig = oauthConfig
	}

	priorSettings := existing.Settings
	eventsZero := isZeroEventSubscriptions(manifest.Settings.EventSubscriptions)
	interactivityZero := isZeroInteractivity(manifest.Settings.Interactivity)
	if len(manifest.Settings.AllowedIPAddressRanges) == 0 && !manifest.Settings.OrgDeployEnabled &&
		!manifest.Settings.SocketModeEnabled && eventsZero && interactivityZero && priorSettings == nil {
		state.Settings = nil
	} else {
		ps := priorSettings
		if ps == nil {
			ps = &AppSettings{}
		}
		allowedIPs, d := normList(ctx, manifest.Settings.AllowedIPAddressRanges, ps.AllowedIPAddressRanges)
		diags.Append(d...)
		settings := &AppSettings{
			AllowedIPAddressRanges: allowedIPs,
			OrgDeployEnabled:       normBool(manifest.Settings.OrgDeployEnabled, ps.OrgDeployEnabled),
			SocketModeEnabled:      normBool(manifest.Settings.SocketModeEnabled, ps.SocketModeEnabled),
		}
		if !eventsZero || ps.EventSubscriptions != nil {
			priorEvents := ps.EventSubscriptions
			if priorEvents == nil {
				priorEvents = &AppEventSubscriptions{}
			}
			botEvents, d := normList(ctx, manifest.Settings.EventSubscriptions.BotEvents, priorEvents.BotEvents)
			diags.Append(d...)
			userEvents, d := normList(ctx, manifest.Settings.EventSubscriptions.UserEvents, priorEvents.UserEvents)
			diags.Append(d...)
			settings.EventSubscriptions = &AppEventSubscriptions{
				RequestURL: normString(manifest.Settings.EventSubscriptions.RequestUrl, priorEvents.RequestURL),
				BotEvents:  botEvents,
				UserEvents: userEvents,
			}
		}
		if !interactivityZero || ps.Interactivity != nil {
			priorInteractivity := ps.Interactivity
			if priorInteractivity == nil {
				priorInteractivity = &AppInteractivity{}
			}
			settings.Interactivity = &AppInteractivity{
				IsEnabled:             types.BoolValue(manifest.Settings.Interactivity.IsEnabled),
				RequestURL:            normString(manifest.Settings.Interactivity.RequestUrl, priorInteractivity.RequestURL),
				MessageMenuOptionsURL: normString(manifest.Settings.Interactivity.MessageMenuOptionsUrl, priorInteractivity.MessageMenuOptionsURL),
			}
		}
		state.Settings = settings
	}

	return state, diags
}

// normString keeps a non-empty remote value, preserves a prior explicit ""
// and otherwise normalizes "" to null.
func normString(remote string, prior types.String) types.String {
	if remote != "" {
		return types.StringValue(remote)
	}
	if !prior.IsNull() && !prior.IsUnknown() && prior.ValueString() == "" {
		return prior
	}
	return types.StringNull()
}

// normBool keeps a true remote value, preserves a prior known value for a
// false remote and otherwise normalizes false to null.
func normBool(remote bool, prior types.Bool) types.Bool {
	if remote {
		return types.BoolValue(true)
	}
	if prior.IsNull() || prior.IsUnknown() {
		return types.BoolNull()
	}
	return types.BoolValue(false)
}

// normList keeps a non-empty remote list, preserves a prior explicit empty
// list and otherwise normalizes empty to null.
func normList(ctx context.Context, remote []string, prior types.List) (types.List, diag.Diagnostics) {
	if len(remote) > 0 {
		return types.ListValueFrom(ctx, types.StringType, remote)
	}
	if !prior.IsNull() && !prior.IsUnknown() && len(prior.Elements()) == 0 {
		return prior, nil
	}
	return types.ListNull(types.StringType), nil
}

// normManagedList is normList for the attributes that are only managed while
// they are set: a null prior stays null whatever the remote value is.
func normManagedList(ctx context.Context, remote []string, prior types.List) (types.List, diag.Diagnostics) {
	if prior.IsNull() || prior.IsUnknown() {
		return types.ListNull(types.StringType), nil
	}
	return normList(ctx, remote, prior)
}

func isZeroAppHome(h slack.AppHome) bool {
	return !h.HomeTabEnabled && !h.MessagesTabEnabled && !h.MessagesTabReadOnlyEnabled
}

func isZeroBotUser(b slack.BotUser) bool {
	return b.DisplayName == "" && !b.AlwaysOnline
}

// isZeroOAuthScopes ignores the optional lists: Slack only accepts scopes in
// them that are also in Bot or User.
func isZeroOAuthScopes(s appmanifest.OAuthScopes) bool {
	return len(s.Bot) == 0 && len(s.User) == 0
}

func isZeroEventSubscriptions(e slack.EventSubscriptions) bool {
	return e.RequestUrl == "" && len(e.BotEvents) == 0 && len(e.UserEvents) == 0
}

func isZeroInteractivity(i slack.Interactivity) bool {
	return !i.IsEnabled && i.RequestUrl == "" && i.MessageMenuOptionsUrl == ""
}

func shortcutsFromState(shortcuts []AppShortcut) []slack.Shortcut {
	out := make([]slack.Shortcut, 0, len(shortcuts))
	for _, s := range shortcuts {
		out = append(out, slack.Shortcut{
			Name:        s.Name.ValueString(),
			CallbackID:  s.CallbackID.ValueString(),
			Description: s.Description.ValueString(),
			Type:        slack.ShortcutType(s.Type.ValueString()),
		})
	}
	return out
}

func shortcutsToState(shortcuts []slack.Shortcut, prior []AppShortcut) []AppShortcut {
	if len(shortcuts) == 0 {
		if prior != nil && len(prior) == 0 {
			return prior
		}
		return nil
	}
	out := make([]AppShortcut, 0, len(shortcuts))
	for _, s := range shortcuts {
		out = append(out, AppShortcut{
			Name:        types.StringValue(s.Name),
			CallbackID:  types.StringValue(s.CallbackID),
			Description: types.StringValue(s.Description),
			Type:        types.StringValue(string(s.Type)),
		})
	}
	return out
}

func slashCommandsFromState(commands []AppSlashCommand) []slack.ManifestSlashCommand {
	out := make([]slack.ManifestSlashCommand, 0, len(commands))
	for _, c := range commands {
		out = append(out, slack.ManifestSlashCommand{
			Command:      c.Command.ValueString(),
			Description:  c.Description.ValueString(),
			ShouldEscape: c.ShouldEscape.ValueBool(),
			Url:          c.URL.ValueString(),
			UsageHint:    c.UsageHint.ValueString(),
		})
	}
	return out
}

func slashCommandsToState(commands []slack.ManifestSlashCommand, prior []AppSlashCommand) []AppSlashCommand {
	if len(commands) == 0 {
		if prior != nil && len(prior) == 0 {
			return prior
		}
		return nil
	}
	out := make([]AppSlashCommand, 0, len(commands))
	for i, c := range commands {
		var p AppSlashCommand
		if i < len(prior) {
			p = prior[i]
		}
		out = append(out, AppSlashCommand{
			Command:      types.StringValue(c.Command),
			Description:  types.StringValue(c.Description),
			ShouldEscape: normBool(c.ShouldEscape, p.ShouldEscape),
			URL:          normString(c.Url, p.URL),
			UsageHint:    normString(c.UsageHint, p.UsageHint),
		})
	}
	return out
}

func workflowStepsFromState(steps []AppWorkflowStep) []slack.WorkflowStep {
	out := make([]slack.WorkflowStep, 0, len(steps))
	for _, s := range steps {
		out = append(out, slack.WorkflowStep{
			Name:       s.Name.ValueString(),
			CallbackID: s.CallbackID.ValueString(),
		})
	}
	return out
}

func workflowStepsToState(steps []slack.WorkflowStep, prior []AppWorkflowStep) []AppWorkflowStep {
	if len(steps) == 0 {
		if prior != nil && len(prior) == 0 {
			return prior
		}
		return nil
	}
	out := make([]AppWorkflowStep, 0, len(steps))
	for _, s := range steps {
		out = append(out, AppWorkflowStep{
			Name:       types.StringValue(s.Name),
			CallbackID: types.StringValue(s.CallbackID),
		})
	}
	return out
}

func stringsFromList(ctx context.Context, list types.List) ([]string, diag.Diagnostics) {
	if list.IsNull() || list.IsUnknown() {
		return nil, nil
	}
	var out []string
	diags := list.ElementsAs(ctx, &out, false)
	return out, diags
}
