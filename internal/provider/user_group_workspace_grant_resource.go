package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	frameworkvalidator "github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/langchain-ai/langsmith-go"
	"github.com/langchain-ai/langsmith-go/option"
)

var (
	_ resource.Resource                = &UserGroupWorkspaceGrantResource{}
	_ resource.ResourceWithImportState = &UserGroupWorkspaceGrantResource{}
)

func NewUserGroupWorkspaceGrantResource() resource.Resource {
	return &UserGroupWorkspaceGrantResource{}
}

type UserGroupWorkspaceGrantResource struct{ client *langsmith.Client }

type userGroupWorkspaceGrantResourceModel struct {
	ID          types.String `tfsdk:"id"`
	UserGroupID types.String `tfsdk:"user_group_id"`
	WorkspaceID types.String `tfsdk:"workspace_id"`
	RoleID      types.String `tfsdk:"role_id"`
	RoleName    types.String `tfsdk:"role_name"`
	CreatedAt   types.String `tfsdk:"created_at"`
}

type userGroupWorkspaceGrantAPI struct {
	RoleID    string `json:"role_id"`
	RoleName  string `json:"role_name"`
	CreatedAt string `json:"created_at"`
}

type userGroupWorkspaceGrantCreatePayload struct {
	WorkspaceID string `json:"workspace_id"`
	RoleID      string `json:"role_id"`
}

type userGroupWorkspaceGrantUpdatePayload struct {
	RoleID string `json:"role_id"`
}

func (r *UserGroupWorkspaceGrantResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_user_group_workspace_grant"
}

func (r *UserGroupWorkspaceGrantResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	computed := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	ids := []frameworkvalidator.String{userGroupIDValidator{}}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Gives an organization-wide LangSmith user group a role in a workspace. Members of the user group who belong to the workspace receive this role there. Changing `role_id` updates the grant in place; changing `user_group_id` or `workspace_id` replaces it. Deleting a grant also removes the user group's workspace-only members and access policies attached specifically to that workspace. Policies attached to all granted workspaces remain attached. Import with `<user_group_id>/<workspace_id>`.",
		Attributes: map[string]schema.Attribute{
			"id":            schema.StringAttribute{Computed: true, PlanModifiers: computed, MarkdownDescription: "Grant ID, `<user_group_id>/<workspace_id>`."},
			"user_group_id": schema.StringAttribute{Required: true, PlanModifiers: replace, Validators: ids, MarkdownDescription: "Organization-wide user group ID."},
			"workspace_id":  schema.StringAttribute{Required: true, PlanModifiers: replace, Validators: ids, MarkdownDescription: "Workspace ID."},
			"role_id":       schema.StringAttribute{Required: true, Validators: ids, MarkdownDescription: "Workspace role ID: a built-in workspace role or a custom workspace role in this organization."},
			"created_at":    schema.StringAttribute{Computed: true, PlanModifiers: computed, MarkdownDescription: "Creation timestamp, stable across in-place role changes. Use it to trigger replacement of workspace-scoped policy attachments when the grant is recreated."},
			"role_name":     schema.StringAttribute{Computed: true, MarkdownDescription: "Display name of the workspace role."},
		},
	}
}

func (r *UserGroupWorkspaceGrantResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *UserGroupWorkspaceGrantResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan userGroupWorkspaceGrantResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	grant, err := r.createGrant(ctx, plan.UserGroupID.ValueString(), plan.WorkspaceID.ValueString(), plan.RoleID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to Create LangSmith User Group Workspace Grant", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, userGroupWorkspaceGrantModel(plan.UserGroupID.ValueString(), plan.WorkspaceID.ValueString(), grant))...)
}

func (r *UserGroupWorkspaceGrantResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state userGroupWorkspaceGrantResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	grant, err := r.readGrant(ctx, state.UserGroupID.ValueString(), state.WorkspaceID.ValueString())
	if err != nil {
		if isLangSmithNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to Read LangSmith User Group Workspace Grant", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, userGroupWorkspaceGrantModel(state.UserGroupID.ValueString(), state.WorkspaceID.ValueString(), grant))...)
}

func (r *UserGroupWorkspaceGrantResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state userGroupWorkspaceGrantResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	grant, err := r.updateGrant(ctx, state.UserGroupID.ValueString(), state.WorkspaceID.ValueString(), plan.RoleID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to Update LangSmith User Group Workspace Grant", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, userGroupWorkspaceGrantModel(state.UserGroupID.ValueString(), state.WorkspaceID.ValueString(), grant))...)
}

func (r *UserGroupWorkspaceGrantResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state userGroupWorkspaceGrantResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.deleteGrant(ctx, state.UserGroupID.ValueString(), state.WorkspaceID.ValueString()); err != nil && !isLangSmithNotFound(err) {
		resp.Diagnostics.AddError("Unable to Delete LangSmith User Group Workspace Grant", err.Error())
	}
}

func (r *UserGroupWorkspaceGrantResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	userGroupID, workspaceID, ok := strings.Cut(req.ID, "/")
	if !ok || !validUserGroupIDs(userGroupID, workspaceID) {
		resp.Diagnostics.AddError("Invalid User Group Workspace Grant Import ID", "Use <user_group_id>/<workspace_id> with lowercase UUIDs.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("user_group_id"), userGroupID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), workspaceID)...)
}

func (r *UserGroupWorkspaceGrantResource) createGrant(ctx context.Context, userGroupID, workspaceID, roleID string) (userGroupWorkspaceGrantAPI, error) {
	if !validUserGroupIDs(userGroupID, workspaceID, roleID) {
		return userGroupWorkspaceGrantAPI{}, fmt.Errorf("expected non-zero UUIDs in lowercase canonical form")
	}
	var grant userGroupWorkspaceGrantAPI
	payload := userGroupWorkspaceGrantCreatePayload{WorkspaceID: workspaceID, RoleID: roleID}
	if err := r.client.Post(ctx, userGroupWorkspaceGrantsPath(userGroupID), payload, &grant, option.WithMaxRetries(0)); err != nil {
		return userGroupWorkspaceGrantAPI{}, err
	}
	return grant, nil
}

func (r *UserGroupWorkspaceGrantResource) readGrant(ctx context.Context, userGroupID, workspaceID string) (userGroupWorkspaceGrantAPI, error) {
	if !validUserGroupIDs(userGroupID, workspaceID) {
		return userGroupWorkspaceGrantAPI{}, fmt.Errorf("expected non-zero UUIDs in lowercase canonical form")
	}
	var grant userGroupWorkspaceGrantAPI
	if err := r.client.Get(ctx, userGroupWorkspaceGrantPath(userGroupID, workspaceID), nil, &grant); err != nil {
		return userGroupWorkspaceGrantAPI{}, err
	}
	return grant, nil
}

func (r *UserGroupWorkspaceGrantResource) updateGrant(ctx context.Context, userGroupID, workspaceID, roleID string) (userGroupWorkspaceGrantAPI, error) {
	if !validUserGroupIDs(userGroupID, workspaceID, roleID) {
		return userGroupWorkspaceGrantAPI{}, fmt.Errorf("expected non-zero UUIDs in lowercase canonical form")
	}
	var grant userGroupWorkspaceGrantAPI
	if err := r.client.Patch(ctx, userGroupWorkspaceGrantPath(userGroupID, workspaceID), userGroupWorkspaceGrantUpdatePayload{RoleID: roleID}, &grant); err != nil {
		return userGroupWorkspaceGrantAPI{}, err
	}
	return grant, nil
}

func (r *UserGroupWorkspaceGrantResource) deleteGrant(ctx context.Context, userGroupID, workspaceID string) error {
	if !validUserGroupIDs(userGroupID, workspaceID) {
		return fmt.Errorf("expected non-zero UUIDs in lowercase canonical form")
	}
	return r.client.Delete(ctx, userGroupWorkspaceGrantPath(userGroupID, workspaceID), nil, nil)
}

func userGroupWorkspaceGrantModel(userGroupID, workspaceID string, grant userGroupWorkspaceGrantAPI) *userGroupWorkspaceGrantResourceModel {
	return &userGroupWorkspaceGrantResourceModel{
		ID:          types.StringValue(userGroupID + "/" + workspaceID),
		UserGroupID: types.StringValue(userGroupID),
		WorkspaceID: types.StringValue(workspaceID),
		RoleID:      types.StringValue(grant.RoleID),
		RoleName:    types.StringValue(grant.RoleName),
		CreatedAt:   types.StringValue(grant.CreatedAt),
	}
}

func userGroupWorkspaceGrantsPath(userGroupID string) string {
	return userGroupPath(userGroupID) + "/workspaces"
}

func userGroupWorkspaceGrantPath(userGroupID, workspaceID string) string {
	return userGroupWorkspaceGrantsPath(userGroupID) + "/" + workspaceID
}
