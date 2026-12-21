package provider

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/langchain-ai/langsmith-go"
)

var (
	_ resource.Resource                   = &oauthConnectionResource{}
	_ resource.ResourceWithConfigure      = &oauthConnectionResource{}
	_ resource.ResourceWithImportState    = &oauthConnectionResource{}
	_ resource.ResourceWithValidateConfig = &oauthConnectionResource{}
)

const oauthConnectionsPath = "v1/agent-auth/connections"
const oauthProvidersPath = "v1/agent-auth/oauth-providers"

const (
	oauthGrantAuthorizationCode = "authorization_code"
	oauthGrantClientCredentials = "client_credentials"
)

type oauthConnectionResource struct {
	client *langsmith.Client
}

type oauthConnectionModel struct {
	ID                      types.String `tfsdk:"id"`
	WorkspaceID             types.String `tfsdk:"workspace_id"`
	Slug                    types.String `tfsdk:"slug"`
	DisplayName             types.String `tfsdk:"display_name"`
	OAuthProviderID         types.String `tfsdk:"oauth_provider_id"`
	ClientID                types.String `tfsdk:"client_id"`
	ClientSecretEnv         types.String `tfsdk:"client_secret_env"`
	ClientSecretVersion     types.String `tfsdk:"client_secret_version"`
	GrantType               types.String `tfsdk:"grant_type"`
	AuthorizationURL        types.String `tfsdk:"authorization_url"`
	AuthorizationParams     types.Map    `tfsdk:"authorization_params"`
	TokenURL                types.String `tfsdk:"token_url"`
	TokenEndpointAuthMethod types.String `tfsdk:"token_endpoint_auth_method"`
	DefaultScopes           types.Set    `tfsdk:"default_scopes"`
	AllowedScopes           types.Set    `tfsdk:"allowed_scopes"`
	AllowedOrigins          types.Set    `tfsdk:"allowed_origins"`
}

type oauthConnectionAPI struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	DisplayName string `json:"display_name"`
	Credential  struct {
		Kind            string `json:"kind"`
		OAuthProviderID string `json:"oauth_provider_id"`
	} `json:"credential"`
}

type oauthProviderAPI struct {
	ClientID                string            `json:"client_id"`
	AuthorizationURL        string            `json:"authorization_url"`
	AuthorizationParams     map[string]string `json:"authorization_params"`
	TokenURL                string            `json:"token_url"`
	TokenEndpointAuthMethod string            `json:"token_endpoint_auth_method"`
	GrantType               string            `json:"grant_type"`
	DefaultScopes           []string          `json:"default_scopes"`
	AllowedScopes           []string          `json:"allowed_scopes"`
	AllowedOrigins          []string          `json:"allowed_origins"`
}

func NewOAuthConnectionResource() resource.Resource {
	return &oauthConnectionResource{}
}

func (r *oauthConnectionResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_oauth_connection"
}

func (r *oauthConnectionResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	required := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Required: true, MarkdownDescription: description, Validators: []validator.String{stringvalidator.LengthAtLeast(1)}, PlanModifiers: replace}
	}
	inPlace := func(description string) schema.StringAttribute {
		attribute := required(description)
		attribute.PlanModifiers = nil
		return attribute
	}
	scopes := func(description string) schema.SetAttribute {
		return schema.SetAttribute{
			Optional: true, Computed: true, ElementType: types.StringType,
			Default:             setdefault.StaticValue(types.SetValueMust(types.StringType, nil)),
			MarkdownDescription: description,
		}
	}
	authMethod := inPlace("OAuth token endpoint authentication method: `client_secret_basic`, `client_secret_post`, `private_key_jwt` or `none`. With `private_key_jwt` LangSmith signs each token request with the client's RSA private key (RFC 7523), which `client_secret_env` then holds in PEM form; it is for `authorization_code` only. Changing to or from `private_key_jwt` sends `client_secret_env`'s value as the new credential. Updates the owned provider in place.")
	authMethod.Validators = []validator.String{stringvalidator.OneOf("client_secret_basic", "client_secret_post", oauthPrivateKeyJWT, "none")}
	displayName := inPlace("Connection display name. Updates in place without renaming the OAuth provider.")
	authorizationURL := inPlace("OAuth authorization endpoint URL. Required for `authorization_code` and omitted for `client_credentials`. Updates the owned provider in place.")
	authorizationURL.Required = false
	authorizationURL.Optional = true
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages a workspace OAuth2 connection and its owned OAuth app. This does not authorize a user or store tokens. With `grant_type = \"authorization_code\"`, the default, register the LangSmith callback URL with your OAuth app before use; each owner then authorizes in a browser. With `client_credentials`, LangSmith acquires an owner's token from the client ID and secret alone, with no browser, and acquires it again when it expires; the client must be confidential. Provider settings update the owned provider in place: users keep their authorizations, and changes to token settings or the client secret make LangSmith refresh existing tokens. Changing `client_id` also updates in place, but refresh tokens issued to the old client do not work with the new one, so users must authorize again. Changing `slug` or `workspace_id` replaces the connection and deletes its linked credentials; do not use `create_before_destroy` with an unchanged slug.\n\n" +
			"Client secrets are read locally from `client_secret_env` on creation and whenever `client_secret_env` or `client_secret_version` changes, and are never stored in Terraform state. Set `client_secret_version` to a nonsecret revision and change it after updating the environment variable to rotate the secret. Changing an environment variable alone is not detected.\n\n" +
			"Import with `<connection_id>` or `<workspace_id>/<connection_id>`. Public provider configuration is recovered on refresh, but `client_secret_env` and `client_secret_version` cannot be recovered; configuring them after import sends the secret on the next apply. The API does not expose secret values, so secret-value drift cannot be detected.",
		Attributes: map[string]schema.Attribute{
			"id":                    schema.StringAttribute{Computed: true, Description: "Connection ID.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"oauth_provider_id":     schema.StringAttribute{Computed: true, Description: "ID of the OAuth provider owned by this connection.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"workspace_id":          schema.StringAttribute{Optional: true, Description: "Workspace owning the connection. Defaults to the provider workspace. Changes require replacement.", PlanModifiers: replace},
			"slug":                  required("Connection slug, usable as a managed tool server's agent_auth_connection_slug. Changes require replacement."),
			"display_name":          displayName,
			"client_id":             inPlace("OAuth app client ID. Updates the owned provider in place; users must authorize again, since their refresh tokens belong to the old client."),
			"client_secret_env":     schema.StringAttribute{Optional: true, MarkdownDescription: "Name of the local environment variable containing the OAuth app secret, not the secret itself: the client secret, or with `private_key_jwt` the unencrypted PEM RSA private key (2048 bits or more). Required for confidential client authentication. Changing it sends the named variable's value as the new secret.", Validators: []validator.String{stringvalidator.LengthAtLeast(1)}},
			"client_secret_version": schema.StringAttribute{Optional: true, MarkdownDescription: "Nonsecret rotation revision. Change this after updating the environment secret to send the new secret in place. The revision, but not the secret, is stored in state.", Validators: []validator.String{stringvalidator.LengthAtLeast(1)}},
			"grant_type": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString(oauthGrantAuthorizationCode),
				MarkdownDescription: "OAuth grant: `authorization_code` (default) or `client_credentials`. Changes require replacement.",
				Validators:          []validator.String{stringvalidator.OneOf(oauthGrantAuthorizationCode, oauthGrantClientCredentials)},
				PlanModifiers:       replace,
			},
			"authorization_url": authorizationURL,
			"authorization_params": schema.MapAttribute{
				Optional: true, Computed: true, ElementType: types.StringType,
				PlanModifiers:       []planmodifier.Map{mapplanmodifier.UseStateForUnknown()},
				MarkdownDescription: "Extra query parameters added to the OAuth authorization URL (for example `resource` for RFC 8707 MCP resource indicators, which LangSmith also sends on token requests). Must be omitted for `client_credentials`. When omitted, the provider's current parameters are kept. Updates in place and refreshes existing tokens.",
			},
			"token_url":                  inPlace("OAuth token endpoint URL. Updates the owned provider in place."),
			"token_endpoint_auth_method": authMethod,
			"default_scopes":             scopes("Default OAuth scopes. Defaults to an empty set. Updates in place."),
			"allowed_scopes":             scopes("Allowed OAuth scopes. Defaults to an empty set. Updates in place."),
			"allowed_origins": schema.SetAttribute{
				Optional: true, Computed: true, ElementType: types.StringType,
				PlanModifiers:       []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
				MarkdownDescription: "Server origins, as bare `https://host[:port]`, that may receive this connection's tokens. A `langsmith_managed_tool_server` can use the connection only when its `upstream_url` origin is listed. At most 10. When omitted, the provider's current origins are kept. Updates in place; adding an origin makes users authorize again.",
			},
		},
	}
}

func (r *oauthConnectionResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config oauthConnectionModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	clientCredentials := config.GrantType.ValueString() == oauthGrantClientCredentials
	if !config.GrantType.IsUnknown() && !config.AuthorizationURL.IsUnknown() {
		switch {
		case clientCredentials && !config.AuthorizationURL.IsNull():
			resp.Diagnostics.AddAttributeError(path.Root("authorization_url"), "Unexpected OAuth Authorization URL", errOAuthClientCredentialsAuthorizationURL.Error())
		case !clientCredentials && config.AuthorizationURL.IsNull():
			resp.Diagnostics.AddAttributeError(path.Root("authorization_url"), "Missing OAuth Authorization URL", errOAuthAuthorizationURL.Error())
		}
	}
	if !config.GrantType.IsUnknown() && clientCredentials && !config.AuthorizationParams.IsNull() && !config.AuthorizationParams.IsUnknown() && len(config.AuthorizationParams.Elements()) > 0 {
		resp.Diagnostics.AddAttributeError(path.Root("authorization_params"), "Unexpected OAuth Authorization Params", errOAuthClientCredentialsAuthorizationParams.Error())
	}
	if config.TokenEndpointAuthMethod.IsUnknown() || config.TokenEndpointAuthMethod.IsNull() || config.ClientSecretEnv.IsUnknown() {
		return
	}
	if clientCredentials && (config.TokenEndpointAuthMethod.ValueString() == "none" || config.TokenEndpointAuthMethod.ValueString() == oauthPrivateKeyJWT) {
		resp.Diagnostics.AddAttributeError(path.Root("token_endpoint_auth_method"), "Public Client Credentials Client", errOAuthClientCredentialsPublic.Error())
		return
	}
	if config.TokenEndpointAuthMethod.ValueString() == "none" {
		if !config.ClientSecretEnv.IsNull() {
			resp.Diagnostics.AddAttributeError(path.Root("client_secret_env"), "Invalid OAuth Secret Reference", errOAuthPublicClientSecret.Error())
		}
		return
	}
	if config.ClientSecretEnv.IsNull() || config.ClientSecretEnv.ValueString() == "" {
		resp.Diagnostics.AddAttributeError(path.Root("client_secret_env"), "Missing OAuth Secret Reference", errOAuthSecretEnv.Error())
	}
}

func (r *oauthConnectionResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*langsmith.Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected Resource Configure Type", fmt.Sprintf("Expected *langsmith.Client, got %T", req.ProviderData))
		return
	}
	r.client = client
}

func (r *oauthConnectionResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan oauthConnectionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	model, err := r.createOAuthConnection(ctx, plan)
	if err != nil {
		resp.Diagnostics.AddError("Unable to Create OAuth Connection", oauthConnectionError(err))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
}

func (r *oauthConnectionResource) createOAuthConnection(ctx context.Context, plan oauthConnectionModel) (oauthConnectionModel, error) {
	provider := map[string]any{
		"client_id":                  plan.ClientID.ValueString(),
		"token_url":                  plan.TokenURL.ValueString(),
		"token_endpoint_auth_method": plan.TokenEndpointAuthMethod.ValueString(),
		"grant_type":                 plan.GrantType.ValueString(),
	}
	if !plan.AuthorizationURL.IsNull() {
		provider["authorization_url"] = plan.AuthorizationURL.ValueString()
	}
	if plan.TokenEndpointAuthMethod.ValueString() != "none" {
		secret, ok := os.LookupEnv(plan.ClientSecretEnv.ValueString())
		if plan.ClientSecretEnv.IsNull() || !ok || secret == "" {
			return plan, errOAuthSecretEnv
		}
		provider["client_secret"] = secret
	} else if !plan.ClientSecretEnv.IsNull() {
		return plan, errOAuthPublicClientSecret
	}
	var defaultScopes, allowedScopes []string
	if diags := plan.DefaultScopes.ElementsAs(ctx, &defaultScopes, false); diags.HasError() {
		return plan, errors.New("invalid scopes")
	}
	if diags := plan.AllowedScopes.ElementsAs(ctx, &allowedScopes, false); diags.HasError() {
		return plan, errors.New("invalid scopes")
	}
	provider["default_scopes"] = defaultScopes
	provider["allowed_scopes"] = allowedScopes
	if origins, configured, err := oauthAllowedOrigins(ctx, plan); err != nil {
		return plan, err
	} else if configured {
		provider["allowed_origins"] = origins
	} else {
		plan.AllowedOrigins = oauthScopeSet(nil)
	}
	if params, configured, err := oauthAuthorizationParams(ctx, plan); err != nil {
		return plan, err
	} else if configured {
		provider["authorization_params"] = params
	} else {
		plan.AuthorizationParams = oauthStringMap(nil)
	}
	payload := map[string]any{
		"slug": plan.Slug.ValueString(), "display_name": plan.DisplayName.ValueString(),
		"credential": map[string]any{"kind": "oauth2", "provider": provider},
	}
	var result oauthConnectionAPI
	if err := r.client.Post(ctx, oauthConnectionsPath, payload, &result, workspaceOpts(plan.WorkspaceID)...); err != nil {
		return plan, err
	}
	return oauthConnectionFromAPI(result, plan)
}

func (r *oauthConnectionResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state oauthConnectionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	model, err := r.readOAuthConnection(ctx, state)
	if err != nil {
		if isLangSmithNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to Read OAuth Connection", oauthConnectionError(err))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
}

func (r *oauthConnectionResource) readOAuthConnection(ctx context.Context, state oauthConnectionModel) (oauthConnectionModel, error) {
	var result oauthConnectionAPI
	if err := r.client.Get(ctx, oauthConnectionPath(state.ID.ValueString()), nil, &result, workspaceOpts(state.WorkspaceID)...); err != nil {
		return state, err
	}
	model, err := oauthConnectionFromAPI(result, state)
	if err != nil {
		return state, err
	}
	var provider oauthProviderAPI
	if err := r.client.Get(ctx, oauthProvidersPath+"/"+url.PathEscape(model.OAuthProviderID.ValueString()), nil, &provider, workspaceOpts(state.WorkspaceID)...); err != nil {
		if isLangSmithNotFound(err) {
			return state, errOAuthProviderMissing
		}
		return state, err
	}
	if provider.GrantType != oauthGrantAuthorizationCode && provider.GrantType != oauthGrantClientCredentials {
		return state, errOAuthGrantType
	}
	model.ClientID = types.StringValue(provider.ClientID)
	model.GrantType = types.StringValue(provider.GrantType)
	model.AuthorizationURL = types.StringNull()
	if provider.AuthorizationURL != "" {
		model.AuthorizationURL = types.StringValue(provider.AuthorizationURL)
	}
	model.AuthorizationParams = oauthStringMap(provider.AuthorizationParams)
	model.TokenURL = types.StringValue(provider.TokenURL)
	model.TokenEndpointAuthMethod = types.StringValue(provider.TokenEndpointAuthMethod)
	model.DefaultScopes = oauthScopeSet(provider.DefaultScopes)
	model.AllowedScopes = oauthScopeSet(provider.AllowedScopes)
	model.AllowedOrigins = oauthScopeSet(provider.AllowedOrigins)
	return model, nil
}

func (r *oauthConnectionResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan oauthConnectionModel
	var state oauthConnectionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = state.ID
	plan.OAuthProviderID = state.OAuthProviderID
	model, err := r.updateOAuthConnection(ctx, plan, state)
	if err != nil {
		resp.Diagnostics.AddError("Unable to Update OAuth Connection", oauthConnectionError(err))
		return
	}
	if model.AllowedOrigins.IsUnknown() {
		model.AllowedOrigins = state.AllowedOrigins
		if model.AllowedOrigins.IsNull() || model.AllowedOrigins.IsUnknown() {
			model.AllowedOrigins = oauthScopeSet(nil)
		}
	}
	if model.AuthorizationParams.IsUnknown() {
		model.AuthorizationParams = state.AuthorizationParams
		if model.AuthorizationParams.IsNull() || model.AuthorizationParams.IsUnknown() {
			model.AuthorizationParams = oauthStringMap(nil)
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
}

// updateOAuthConnection patches the owned provider and then the connection's
// display name. LangSmith keeps users' authorizations across provider changes
// and only expires their access tokens when token settings or the secret change.
func (r *oauthConnectionResource) updateOAuthConnection(ctx context.Context, plan, state oauthConnectionModel) (oauthConnectionModel, error) {
	provider, err := oauthProviderPatch(ctx, plan, state)
	if err != nil {
		return plan, err
	}
	providerPath := oauthProvidersPath + "/" + url.PathEscape(plan.OAuthProviderID.ValueString())
	if err := r.client.Patch(ctx, providerPath, provider, nil, workspaceOpts(plan.WorkspaceID)...); err != nil {
		if isLangSmithNotFound(err) {
			return plan, errOAuthProviderMissing
		}
		return plan, err
	}
	if plan.DisplayName.Equal(state.DisplayName) {
		return plan, nil
	}
	var result oauthConnectionAPI
	payload := map[string]string{"display_name": plan.DisplayName.ValueString()}
	if err := r.client.Patch(ctx, oauthConnectionPath(plan.ID.ValueString()), payload, &result, workspaceOpts(plan.WorkspaceID)...); err != nil {
		return plan, err
	}
	return oauthConnectionFromAPI(result, plan)
}

// oauthProviderPatch builds the provider update. Unchanged public settings are
// resent; LangSmith ignores values that match. The secret is read from the
// environment only when the reference or revision changes or the client
// becomes confidential, and is cleared when the client becomes public.
func oauthProviderPatch(ctx context.Context, plan, state oauthConnectionModel) (map[string]any, error) {
	var defaultScopes, allowedScopes []string
	if diags := plan.DefaultScopes.ElementsAs(ctx, &defaultScopes, false); diags.HasError() {
		return nil, errors.New("invalid scopes")
	}
	if diags := plan.AllowedScopes.ElementsAs(ctx, &allowedScopes, false); diags.HasError() {
		return nil, errors.New("invalid scopes")
	}
	if defaultScopes == nil {
		defaultScopes = []string{}
	}
	if allowedScopes == nil {
		allowedScopes = []string{}
	}
	provider := map[string]any{
		"client_id":                  plan.ClientID.ValueString(),
		"token_url":                  plan.TokenURL.ValueString(),
		"token_endpoint_auth_method": plan.TokenEndpointAuthMethod.ValueString(),
		"default_scopes":             defaultScopes,
		"allowed_scopes":             allowedScopes,
	}
	if !plan.AuthorizationURL.IsNull() {
		provider["authorization_url"] = plan.AuthorizationURL.ValueString()
	}
	if origins, configured, err := oauthAllowedOrigins(ctx, plan); err != nil {
		return nil, err
	} else if configured && !plan.AllowedOrigins.Equal(state.AllowedOrigins) {
		provider["allowed_origins"] = origins
	}
	if params, configured, err := oauthAuthorizationParams(ctx, plan); err != nil {
		return nil, err
	} else if configured && !plan.AuthorizationParams.Equal(state.AuthorizationParams) {
		provider["authorization_params"] = params
	}
	public := plan.TokenEndpointAuthMethod.ValueString() == "none"
	switch {
	case public && !plan.ClientSecretEnv.IsNull():
		return nil, errOAuthPublicClientSecret
	case public && state.TokenEndpointAuthMethod.ValueString() != "none":
		provider["client_secret"] = nil
	// A private_key_jwt provider keeps its private key in place of a client
	// secret, so a switch to or from it sends the new credential.
	case !public && (state.TokenEndpointAuthMethod.ValueString() == "none" ||
		(plan.TokenEndpointAuthMethod.ValueString() == oauthPrivateKeyJWT) != (state.TokenEndpointAuthMethod.ValueString() == oauthPrivateKeyJWT) ||
		!plan.ClientSecretEnv.Equal(state.ClientSecretEnv) || !plan.ClientSecretVersion.Equal(state.ClientSecretVersion)):
		secret, ok := os.LookupEnv(plan.ClientSecretEnv.ValueString())
		if plan.ClientSecretEnv.IsNull() || !ok || secret == "" {
			return nil, errOAuthSecretEnv
		}
		provider["client_secret"] = secret
	}
	return provider, nil
}

func (r *oauthConnectionResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state oauthConnectionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.deleteOAuthConnection(ctx, state); err != nil {
		resp.Diagnostics.AddError("Unable to Delete OAuth Connection", oauthConnectionError(err))
	}
}

func (r *oauthConnectionResource) deleteOAuthConnection(ctx context.Context, state oauthConnectionModel) error {
	err := r.client.Delete(ctx, oauthConnectionPath(state.ID.ValueString()), nil, nil, workspaceOpts(state.WorkspaceID)...)
	if isLangSmithNotFound(err) {
		return nil
	}
	return err
}

func (r *oauthConnectionResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	if len(parts) > 2 || parts[0] == "" || (len(parts) == 2 && parts[1] == "") {
		resp.Diagnostics.AddError("Invalid OAuth Connection Import ID", "Use <connection_id> or <workspace_id>/<connection_id>.")
		return
	}
	if len(parts) == 2 {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), parts[0])...)
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), parts[len(parts)-1])...)
}

// oauthAllowedOrigins reports the configured origins. An omitted attribute
// leaves the provider's origins as they are.
func oauthAllowedOrigins(ctx context.Context, plan oauthConnectionModel) ([]string, bool, error) {
	if plan.AllowedOrigins.IsNull() || plan.AllowedOrigins.IsUnknown() {
		return nil, false, nil
	}
	origins := []string{}
	if diags := plan.AllowedOrigins.ElementsAs(ctx, &origins, false); diags.HasError() {
		return nil, false, errors.New("invalid allowed_origins")
	}
	return origins, true, nil
}

// oauthAuthorizationParams reports the configured authorization query
// parameters. An omitted attribute leaves the provider's parameters as they are.
func oauthAuthorizationParams(ctx context.Context, plan oauthConnectionModel) (map[string]string, bool, error) {
	if plan.AuthorizationParams.IsNull() || plan.AuthorizationParams.IsUnknown() {
		return nil, false, nil
	}
	params := map[string]string{}
	if diags := plan.AuthorizationParams.ElementsAs(ctx, &params, false); diags.HasError() {
		return nil, false, errors.New("invalid authorization_params")
	}
	return params, true, nil
}

func oauthStringMap(values map[string]string) types.Map {
	elements := make(map[string]attr.Value, len(values))
	for key, value := range values {
		elements[key] = types.StringValue(value)
	}
	return types.MapValueMust(types.StringType, elements)
}

func oauthScopeSet(scopes []string) types.Set {
	values := make([]attr.Value, len(scopes))
	for i, scope := range scopes {
		values[i] = types.StringValue(scope)
	}
	return types.SetValueMust(types.StringType, values)
}

func oauthConnectionPath(id string) string {
	return oauthConnectionsPath + "/" + url.PathEscape(id)
}

func oauthConnectionFromAPI(result oauthConnectionAPI, previous oauthConnectionModel) (oauthConnectionModel, error) {
	if result.ID == "" || result.Slug == "" || result.Credential.Kind != "oauth2" || result.Credential.OAuthProviderID == "" {
		return previous, errors.New("invalid OAuth connection response")
	}
	previous.ID = types.StringValue(result.ID)
	previous.Slug = types.StringValue(result.Slug)
	previous.DisplayName = types.StringValue(result.DisplayName)
	previous.OAuthProviderID = types.StringValue(result.Credential.OAuthProviderID)
	return previous, nil
}

// oauthPrivateKeyJWT signs token requests with the client's private key, which
// client_secret_env holds.
const oauthPrivateKeyJWT = "private_key_jwt"

var errOAuthSecretEnv = errors.New("client_secret_env must name a nonempty environment variable for confidential client authentication")
var errOAuthPublicClientSecret = errors.New("client_secret_env must be omitted when token_endpoint_auth_method is none")
var errOAuthGrantType = errors.New("only authorization_code and client_credentials OAuth providers are supported by this resource")
var errOAuthAuthorizationURL = errors.New("authorization_url is required for authorization_code")
var errOAuthClientCredentialsAuthorizationURL = errors.New("authorization_url must be omitted for client_credentials")
var errOAuthClientCredentialsAuthorizationParams = errors.New("authorization_params must be omitted for client_credentials")
var errOAuthClientCredentialsPublic = errors.New("client_credentials requires client_secret_basic or client_secret_post")

var errOAuthProviderMissing = errors.New("the connection's OAuth provider was not found; verify access or explicitly replace the connection")

func oauthConnectionError(err error) string {
	for _, safe := range []error{errOAuthSecretEnv, errOAuthPublicClientSecret, errOAuthGrantType, errOAuthClientCredentialsAuthorizationParams, errOAuthProviderMissing} {
		if errors.Is(err, safe) {
			return safe.Error()
		}
	}
	if apiErr, ok := errors.AsType[*langsmith.Error](err); ok {
		return fmt.Sprintf("LangSmith OAuth request failed (HTTP %d). Response details are suppressed to protect credentials.", apiErr.StatusCode)
	}
	return "LangSmith OAuth request failed. Details are suppressed to protect credentials; verify the configuration and connectivity."
}
