package provider

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/resourcevalidator"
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
	"github.com/langchain-ai/langsmith-go/option"
)

var (
	_ resource.Resource                     = &managedToolServerCredentialResource{}
	_ resource.ResourceWithConfigure        = &managedToolServerCredentialResource{}
	_ resource.ResourceWithImportState      = &managedToolServerCredentialResource{}
	_ resource.ResourceWithConfigValidators = &managedToolServerCredentialResource{}
)

type managedToolServerCredentialResource struct {
	client *langsmith.Client
}

type managedToolServerCredentialModel struct {
	ID          types.String `tfsdk:"id"`
	ServerID    types.String `tfsdk:"server_id"`
	WorkspaceID types.String `tfsdk:"workspace_id"`
	Fields      types.Map    `tfsdk:"fields"`
	FieldsWO    types.Map    `tfsdk:"fields_wo"`
	// FieldsWOVersion stands in for fields_wo, which no plan or state holds.
	FieldsWOVersion types.Int64 `tfsdk:"fields_wo_version"`
}

func NewManagedToolServerCredentialResource() resource.Resource {
	return &managedToolServerCredentialResource{}
}

func managedToolServerCredentialPath(serverID string) string {
	return managedToolServersPath + "/" + url.PathEscape(serverID) + "/credential"
}

// workspaceOwnerOpts select the workspace and name it as the credential's
// owner, so requests act on the server's workspace credential rather than the
// caller's own.
func workspaceOwnerOpts(workspaceID string) []option.RequestOption {
	return []option.RequestOption{
		option.WithTenantID(workspaceID),
		option.WithQuery("credential_owner_type", "workspace"),
		option.WithQuery("credential_owner_id", workspaceID),
	}
}

func (r *managedToolServerCredentialResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_managed_tool_server_credential"
}

func (r *managedToolServerCredentialResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	nonblank := []validator.String{stringvalidator.RegexMatches(regexp.MustCompile(`^\S+$`), "must be nonblank without whitespace")}
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Stores a secret-backed Managed Tools server's workspace credential, which every caller in the workspace uses, including people calling a kit as themselves. Storing it permanently deletes every other credential on the server (people's own and profiles') and blocks new ones; destroying this resource deletes it. LangSmith never returns credential values, so Terraform cannot detect values changed outside Terraform; change `fields`, or `fields_wo_version` when the values are set write-only through `fields_wo`, to rewrite them. Read removes the resource from state when the server no longer holds a workspace credential, so the next apply stores it again. Requires a user-owned API key with `workspaces:credentials:manage`.",
		Attributes: map[string]schema.Attribute{
			"id":        schema.StringAttribute{Computed: true, MarkdownDescription: "`workspace_id/server_id`.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"server_id": schema.StringAttribute{Required: true, MarkdownDescription: "Workspace secret server the credential authenticates to.", Validators: nonblank, PlanModifiers: replace},
			"workspace_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Workspace that owns the server and the credential. Required because the API names the workspace as the credential's owner.",
				Validators:          nonblank,
				PlanModifiers:       replace,
			},
			"fields": schema.MapAttribute{
				Optional:            true,
				Sensitive:           true,
				ElementType:         types.StringType,
				MarkdownDescription: "Header values keyed by the server's declared `secret_headers`, including any prefix such as `Bearer `. Every declared header must be present. Values are written on create and change and never read back. Set this or `fields_wo_version`.",
				Validators: append(credentialFieldsValidators(),
					mapvalidator.ConflictsWith(path.MatchRoot("fields_wo"), path.MatchRoot("fields_wo_version"))),
			},
		},
	}
	for name, attribute := range writeOnlyCredentialAttributes("on create and whenever the version changes") {
		resp.Schema.Attributes[name] = attribute
	}
}

func (r *managedToolServerCredentialResource) ConfigValidators(context.Context) []resource.ConfigValidator {
	return []resource.ConfigValidator{
		resourcevalidator.ExactlyOneOf(path.MatchRoot("fields"), path.MatchRoot("fields_wo_version")),
	}
}

func (r *managedToolServerCredentialResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *managedToolServerCredentialResource) put(ctx context.Context, plan *managedToolServerCredentialModel, config tfsdk.Config) error {
	values, err := credentialFields(ctx, plan.Fields, plan.FieldsWOVersion, config)
	if err != nil {
		return err
	}
	fields := map[string]string{}
	if diags := values.ElementsAs(ctx, &fields, false); diags.HasError() {
		return errors.New("decode credential fields")
	}
	workspaceID := plan.WorkspaceID.ValueString()
	if err := r.client.Put(ctx, managedToolServerCredentialPath(plan.ServerID.ValueString()), map[string]any{"fields": fields}, nil, workspaceOwnerOpts(workspaceID)...); err != nil {
		return err
	}
	plan.ID = types.StringValue(workspaceID + "/" + plan.ServerID.ValueString())
	return nil
}

func (r *managedToolServerCredentialResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan managedToolServerCredentialModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.put(ctx, &plan, req.Config); err != nil {
		resp.Diagnostics.AddError("Unable to Store Managed Tool Server Credential", managedToolServerCredentialError(err))
		return
	}
	plan.FieldsWO = types.MapNull(types.StringType)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read keeps the resource while the server lists a stored workspace
// credential, and removes it when the server is gone or reports none. A
// credential LangSmith could not check is an error, not a missing one, so an
// outage never plans a rewrite. Only secret servers are accepted, so an import
// never adopts (and a destroy never deletes) another kind of credential.
func (r *managedToolServerCredentialResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state managedToolServerCredentialModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	workspaceID := state.WorkspaceID.ValueString()
	server, found, err := findManagedToolServer(ctx, r.client, state.ServerID.ValueString(), workspaceOwnerOpts(workspaceID))
	if err != nil {
		resp.Diagnostics.AddError("Unable to Read Managed Tool Server Credential", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	if server.Connection.Type != "secret" {
		resp.Diagnostics.AddError("Unsupported Managed Tool Server Credential", fmt.Sprintf("Server %s uses connection type %q; this resource manages only secret servers' workspace credentials.", state.ServerID.ValueString(), server.Connection.Type))
		return
	}
	if server.CredentialStatus == "unavailable" {
		resp.Diagnostics.AddError("Unable to Read Managed Tool Server Credential", "LangSmith could not check the server's workspace credential. Try again once it recovers; the credential stays in state.")
		return
	}
	if !server.HasCredential {
		resp.State.RemoveResource(ctx)
		return
	}
	state.ID = types.StringValue(workspaceID + "/" + state.ServerID.ValueString())
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *managedToolServerCredentialResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan managedToolServerCredentialModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.put(ctx, &plan, req.Config); err != nil {
		resp.Diagnostics.AddError("Unable to Store Managed Tool Server Credential", managedToolServerCredentialError(err))
		return
	}
	plan.FieldsWO = types.MapNull(types.StringType)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *managedToolServerCredentialResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state managedToolServerCredentialModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.Delete(ctx, managedToolServerCredentialPath(state.ServerID.ValueString()), nil, nil, workspaceOwnerOpts(state.WorkspaceID.ValueString())...); err != nil && !isLangSmithNotFound(err) {
		resp.Diagnostics.AddError("Unable to Delete Managed Tool Server Credential", managedToolServerCredentialError(err))
	}
}

// ImportState accepts `workspace_id/server_id`. Imported credentials have no
// fields until the next apply rewrites them from configuration.
func (r *managedToolServerCredentialResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		resp.Diagnostics.AddError("Invalid Managed Tool Server Credential Import ID", "Use workspace_id/server_id.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("server_id"), parts[1])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}

// managedToolServerCredentialError omits response bodies, which can describe
// the rejected credential, and explains the common status codes instead.
func managedToolServerCredentialError(err error) string {
	if errors.Is(err, errCredentialFieldsWithheld) {
		return err.Error()
	}
	var apiErr *langsmith.Error
	if !errors.As(err, &apiErr) {
		return "LangSmith credential request failed. Details are suppressed to protect credentials; verify the configuration and connectivity."
	}
	hint := ""
	switch apiErr.StatusCode {
	case 400:
		hint = " The fields must name exactly the server's declared secret headers."
	case 403:
		hint = " The API key must be user-owned and hold workspaces:credentials:manage."
	case 404:
		hint = " The server was not found in this workspace."
	case 409:
		hint = " A workspace credential works only on a workspace server with connection_type = \"secret\"."
	}
	return fmt.Sprintf("LangSmith credential request failed (HTTP %d). Response details are suppressed to protect credentials.%s", apiErr.StatusCode, hint)
}
