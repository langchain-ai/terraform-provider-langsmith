package provider

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/langchain-ai/langsmith-go"
)

var (
	_ resource.Resource                = &secretConnectionResource{}
	_ resource.ResourceWithConfigure   = &secretConnectionResource{}
	_ resource.ResourceWithImportState = &secretConnectionResource{}
)

const agentAuthCredentialsPath = "v1/agent-auth/credentials"

type secretConnectionResource struct {
	client *langsmith.Client
}

type secretConnectionModel struct {
	ID           types.String `tfsdk:"id"`
	CredentialID types.String `tfsdk:"credential_id"`
	WorkspaceID  types.String `tfsdk:"workspace_id"`
	Slug         types.String `tfsdk:"slug"`
	DisplayName  types.String `tfsdk:"display_name"`
	OwnerType    types.String `tfsdk:"owner_type"`
	OwnerID      types.String `tfsdk:"owner_id"`
	ValueWO      types.String `tfsdk:"value_wo"`
	// ValueWOVersion stands in for value_wo, which no plan or state holds.
	ValueWOVersion types.Int64 `tfsdk:"value_wo_version"`
}

type secretConnectionAPI struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	DisplayName string `json:"display_name"`
	Credential  struct {
		Kind         string `json:"kind"`
		CredentialID string `json:"credential_id"`
		OwnerType    string `json:"owner_type"`
		OwnerID      string `json:"owner_id"`
	} `json:"credential"`
}

type secretCredentialAPI struct {
	CredentialID string `json:"credential_id"`
	Kind         string `json:"kind"`
	OwnerType    string `json:"owner_type"`
	OwnerID      string `json:"owner_id"`
}

func NewSecretConnectionResource() resource.Resource {
	return &secretConnectionResource{}
}

func (r *secretConnectionResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_secret_connection"
}

func (r *secretConnectionResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	nonblank := []validator.String{stringvalidator.RegexMatches(regexp.MustCompile(`^\S+$`), "must be nonblank without whitespace")}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages an Agent Auth secret connection, such as an API key, and one owner's credential in it. Agents and the sandbox proxy read the secret through Agent Auth; LangSmith never returns it. " +
			"The secret is the write-only `value_wo`, kept out of plans and state, and is sent on create and whenever `value_wo_version` changes. " +
			"A connection can hold credentials for several owners. If one with the slug already exists, the credential joins it and the connection takes this resource's display name. " +
			"Destroying the resource deletes only this owner's credential and leaves the connection, which other owners may share; a later resource with the same slug reuses it. Changing `slug`, `workspace_id`, `owner_type` or `owner_id` replaces the credential the same way.\n\n" +
			"Import with `<connection_id>`, `<workspace_id>/<connection_id>`, or a slug in place of the connection ID. The owner and credential are recovered from the connection's only secret credential. An imported connection has no `value_wo_version`, so the next apply rewrites the secret from configuration.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, MarkdownDescription: "Connection ID.", PlanModifiers: keep},
			// A credential deleted outside Terraform refreshes to null and the next
			// apply creates a new one, so only a non-null ID carries into the plan.
			"credential_id": schema.StringAttribute{
				Computed: true, MarkdownDescription: "ID of the owner's credential in the connection.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseNonNullStateForUnknown()},
			},
			"workspace_id": schema.StringAttribute{Optional: true, MarkdownDescription: "Workspace owning the connection. Defaults to the provider workspace. Changes require replacement.", Validators: nonblank, PlanModifiers: replace},
			"slug":         schema.StringAttribute{Required: true, MarkdownDescription: "Connection slug. Changes require replacement.", Validators: nonblank, PlanModifiers: replace},
			"display_name": schema.StringAttribute{Required: true, MarkdownDescription: "Connection display name. Updates in place.", Validators: []validator.String{stringvalidator.LengthAtLeast(1)}},
			"owner_type": schema.StringAttribute{
				Required: true, MarkdownDescription: "Owner of the credential: `workspace`, `profile` (a Managed Tools profile), `user`, `agent` or `agent_identity`. Changes require replacement.",
				Validators: []validator.String{stringvalidator.OneOf("workspace", "profile", "user", "agent", "agent_identity")}, PlanModifiers: replace,
			},
			"owner_id": schema.StringAttribute{Required: true, MarkdownDescription: "ID of the credential's owner. Changes require replacement.", Validators: nonblank, PlanModifiers: replace},
			"value_wo": schema.StringAttribute{
				Optional: true, Sensitive: true, WriteOnly: true,
				MarkdownDescription: "Write-only secret value, kept out of plans and state. Sent on create and whenever `value_wo_version` changes. A plan may leave it null, for example when it should not read secrets; applying a plan that writes the secret requires it.",
				Validators: []validator.String{
					stringvalidator.RegexMatches(regexp.MustCompile(`^[^\r\n\x00]*\S[^\r\n\x00]*$`), "must be nonblank without line breaks; wrap file-sourced values in trimspace()"),
				},
			},
			"value_wo_version": schema.Int64Attribute{
				Required:            true,
				MarkdownDescription: "Version of `value_wo`. Changing it rewrites the secret with the current `value_wo`; derive it from the value's source, for example a hash of the file it comes from.",
			},
		},
	}
}

func (r *secretConnectionResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

var errSecretWithheld = errors.New("value_wo must be set to write the secret: value_wo_version changed or the connection is new")
var errSecretConnectionOwnerUnknown = errors.New("the imported connection must have exactly one secret credential to recover its owner")

// secretValue reads value_wo from configuration.
func secretValue(ctx context.Context, config tfsdk.Config) (string, error) {
	var value types.String
	if diags := config.GetAttribute(ctx, path.Root("value_wo"), &value); diags.HasError() {
		return "", errors.New("read value_wo from configuration")
	}
	if value.IsNull() || value.IsUnknown() || strings.TrimSpace(value.ValueString()) == "" {
		return "", errSecretWithheld
	}
	return value.ValueString(), nil
}

func (r *secretConnectionResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan secretConnectionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	value, err := secretValue(ctx, req.Config)
	if err == nil {
		plan, err = r.createSecretConnection(ctx, plan, value)
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to Create Secret Connection", secretConnectionError(err))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *secretConnectionResource) createSecretConnection(ctx context.Context, plan secretConnectionModel, value string) (secretConnectionModel, error) {
	payload := map[string]any{
		"slug": plan.Slug.ValueString(), "display_name": plan.DisplayName.ValueString(),
		"credential": map[string]any{
			"kind": "secret", "owner_type": plan.OwnerType.ValueString(),
			"owner_id": plan.OwnerID.ValueString(), "value": value,
		},
	}
	var result secretConnectionAPI
	if err := r.client.Post(ctx, oauthConnectionsPath, payload, &result, workspaceOpts(plan.WorkspaceID)...); err != nil {
		return plan, err
	}
	model, err := secretConnectionFromAPI(result, plan)
	if err != nil {
		return plan, err
	}
	// The create response leaves out the credential, so read it back by owner.
	model.ValueWOVersion = plan.ValueWOVersion
	if model, err = r.readSecretConnection(ctx, model); err != nil {
		return plan, err
	}
	if model.CredentialID.IsNull() {
		return model, errors.New("invalid secret connection response")
	}
	if !model.DisplayName.Equal(plan.DisplayName) {
		// The credential joined a connection with the slug that already existed,
		// and this resource sets its name, as it does on update. Renaming only
		// after the create succeeds leaves connections the create rejects
		// (OAuth, internal) unchanged. A caller may add credentials but not
		// rename connections: then remove the credential, which state would not
		// hold and which would block the next create.
		renamed, err := r.renameSecretConnection(ctx, model, plan.DisplayName.ValueString())
		if err != nil {
			_ = r.client.Delete(ctx, agentAuthCredentialsPath+"/"+url.PathEscape(model.CredentialID.ValueString()), nil, nil, workspaceOpts(plan.WorkspaceID)...)
			return plan, err
		}
		model = renamed
	}
	model.ValueWO = types.StringNull()
	return model, nil
}

func (r *secretConnectionResource) renameSecretConnection(ctx context.Context, model secretConnectionModel, displayName string) (secretConnectionModel, error) {
	var result secretConnectionAPI
	payload := map[string]string{"display_name": displayName}
	if err := r.client.Patch(ctx, oauthConnectionPath(model.ID.ValueString()), payload, &result, workspaceOpts(model.WorkspaceID)...); err != nil {
		return model, err
	}
	model.DisplayName = types.StringValue(result.DisplayName)
	return model, nil
}

func (r *secretConnectionResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state secretConnectionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	model, err := r.readSecretConnection(ctx, state)
	if err != nil {
		if isLangSmithNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to Read Secret Connection", secretConnectionError(err))
		return
	}
	if model.CredentialID.IsNull() {
		resp.Diagnostics.AddWarning("Secret Connection Credential Missing", "The connection has no secret credential for this owner; the next apply creates it again.")
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
}

// readSecretConnection refreshes the connection and its owner's credential.
// Without an owner in state, as after import, the owner comes from the
// connection's only secret credential.
func (r *secretConnectionResource) readSecretConnection(ctx context.Context, state secretConnectionModel) (secretConnectionModel, error) {
	id := state.ID.ValueString()
	if _, err := uuid.Parse(id); err != nil {
		resolved, err := r.connectionForSlug(ctx, state.WorkspaceID, id)
		if err != nil {
			return state, err
		}
		id = resolved.ID
	}
	if state.OwnerType.IsNull() || state.OwnerID.IsNull() {
		owner, err := r.onlySecretCredential(ctx, state.WorkspaceID, id)
		if err != nil {
			return state, err
		}
		state.OwnerType = types.StringValue(owner.OwnerType)
		state.OwnerID = types.StringValue(owner.OwnerID)
	}
	query := url.Values{"credential_owner_type": {state.OwnerType.ValueString()}, "credential_owner_id": {state.OwnerID.ValueString()}}
	var result secretConnectionAPI
	if err := r.client.Get(ctx, oauthConnectionPath(id)+"?"+query.Encode(), nil, &result, workspaceOpts(state.WorkspaceID)...); err != nil {
		return state, err
	}
	return secretConnectionFromAPI(result, state)
}

// connectionForSlug returns the connection with the slug, or a 404 error.
func (r *secretConnectionResource) connectionForSlug(ctx context.Context, workspaceID types.String, slug string) (secretConnectionAPI, error) {
	var result struct {
		Items []secretConnectionAPI `json:"items"`
	}
	query := url.Values{"slug": {slug}}
	if err := r.client.Get(ctx, oauthConnectionsPath+"?"+query.Encode(), nil, &result, workspaceOpts(workspaceID)...); err != nil {
		return secretConnectionAPI{}, err
	}
	if len(result.Items) != 1 || result.Items[0].ID == "" {
		return secretConnectionAPI{}, &langsmith.Error{StatusCode: 404}
	}
	return result.Items[0], nil
}

func (r *secretConnectionResource) onlySecretCredential(ctx context.Context, workspaceID types.String, connectionID string) (secretCredentialAPI, error) {
	var result struct {
		Items []secretCredentialAPI `json:"items"`
	}
	query := url.Values{"connection_id": {connectionID}, "kind": {"secret"}, "page_size": {"2"}}
	if err := r.client.Get(ctx, agentAuthCredentialsPath+"?"+query.Encode(), nil, &result, workspaceOpts(workspaceID)...); err != nil {
		return secretCredentialAPI{}, err
	}
	if len(result.Items) != 1 || result.Items[0].OwnerType == "" || result.Items[0].OwnerID == "" {
		return secretCredentialAPI{}, errSecretConnectionOwnerUnknown
	}
	return result.Items[0], nil
}

func (r *secretConnectionResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state secretConnectionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = state.ID
	plan.CredentialID = state.CredentialID
	value := ""
	if !plan.ValueWOVersion.Equal(state.ValueWOVersion) {
		var err error
		if value, err = secretValue(ctx, req.Config); err != nil {
			resp.Diagnostics.AddError("Unable to Update Secret Connection", secretConnectionError(err))
			return
		}
	}
	model, err := r.updateSecretConnection(ctx, plan, state, value)
	if err != nil {
		resp.Diagnostics.AddError("Unable to Update Secret Connection", secretConnectionError(err))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
}

// updateSecretConnection renames the connection and, when value is set,
// replaces the owner's secret.
func (r *secretConnectionResource) updateSecretConnection(ctx context.Context, plan, state secretConnectionModel, value string) (secretConnectionModel, error) {
	currentName := state.DisplayName
	if value != "" && (plan.CredentialID.IsNull() || plan.CredentialID.ValueString() == "") {
		// The owner's credential was deleted: creating it again adds it to the
		// existing connection, and sets its name.
		created, err := r.createSecretConnection(ctx, plan, value)
		if err != nil {
			return plan, err
		}
		plan.ID, plan.CredentialID, currentName = created.ID, created.CredentialID, created.DisplayName
	} else if value != "" {
		credentialPath := agentAuthCredentialsPath + "/" + url.PathEscape(plan.CredentialID.ValueString())
		if err := r.client.Patch(ctx, credentialPath, map[string]string{"secret": value}, nil, workspaceOpts(plan.WorkspaceID)...); err != nil {
			return plan, err
		}
	}
	if !plan.DisplayName.Equal(currentName) {
		var err error
		if plan, err = r.renameSecretConnection(ctx, plan, plan.DisplayName.ValueString()); err != nil {
			return plan, err
		}
	}
	plan.ValueWO = types.StringNull()
	return plan, nil
}

func (r *secretConnectionResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state secretConnectionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.deleteSecretConnection(ctx, state); err != nil {
		resp.Diagnostics.AddError("Unable to Delete Secret Connection", secretConnectionError(err))
	}
}

// deleteSecretConnection deletes the owner's credential and keeps the
// connection. Deleting a connection deletes every credential in it, and the API
// cannot delete one only while it is empty, so another owner's credential added
// concurrently would be lost.
func (r *secretConnectionResource) deleteSecretConnection(ctx context.Context, state secretConnectionModel) error {
	id := state.CredentialID.ValueString()
	if id == "" {
		return nil
	}
	err := r.client.Delete(ctx, agentAuthCredentialsPath+"/"+url.PathEscape(id), nil, nil, workspaceOpts(state.WorkspaceID)...)
	if err != nil && !isLangSmithNotFound(err) {
		return err
	}
	return nil
}

// ImportState accepts `<connection>` or `<workspace_id>/<connection>`, where
// the connection is its ID or slug. Read resolves a slug and the owner.
func (r *secretConnectionResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	valid := len(parts) == 1 || len(parts) == 2
	for _, part := range parts {
		valid = valid && strings.TrimSpace(part) != ""
	}
	if !valid {
		resp.Diagnostics.AddError("Invalid Secret Connection Import ID", "Use <connection_id_or_slug> or <workspace_id>/<connection_id_or_slug>.")
		return
	}
	if len(parts) == 2 {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), parts[0])...)
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), parts[len(parts)-1])...)
}

func secretConnectionFromAPI(result secretConnectionAPI, previous secretConnectionModel) (secretConnectionModel, error) {
	if result.ID == "" || result.Slug == "" || result.Credential.Kind != "secret" {
		return previous, errors.New("invalid secret connection response")
	}
	previous.ID = types.StringValue(result.ID)
	previous.Slug = types.StringValue(result.Slug)
	previous.DisplayName = types.StringValue(result.DisplayName)
	previous.CredentialID = types.StringNull()
	if result.Credential.CredentialID != "" {
		previous.CredentialID = types.StringValue(result.Credential.CredentialID)
	}
	if previous.CredentialID.IsNull() {
		// A missing credential plans a secret write, which creates it again.
		previous.ValueWOVersion = types.Int64Null()
	}
	return previous, nil
}

func secretConnectionError(err error) string {
	for _, safe := range []error{errSecretWithheld, errSecretConnectionOwnerUnknown} {
		if errors.Is(err, safe) {
			return safe.Error()
		}
	}
	var apiErr *langsmith.Error
	if !errors.As(err, &apiErr) {
		return "LangSmith Agent Auth request failed. Details are suppressed to protect credentials; verify the configuration and connectivity."
	}
	hint := ""
	switch apiErr.StatusCode {
	case 403:
		hint = " The API key needs workspaces:credentials:manage."
	case 404:
		hint = " The connection, or the credential's owner, was not found in this workspace."
	case 409:
		hint = " A connection with this slug already exists; import it instead."
	}
	return fmt.Sprintf("LangSmith Agent Auth request failed (HTTP %d). Response details are suppressed to protect credentials.%s", apiErr.StatusCode, hint)
}
