package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	frameworkvalidator "github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/langchain-ai/langsmith-go"
	"github.com/langchain-ai/langsmith-go/option"
)

var (
	_ resource.Resource                   = &UserGroupResource{}
	_ resource.ResourceWithImportState    = &UserGroupResource{}
	_ resource.ResourceWithValidateConfig = &UserGroupResource{}
)

const userGroupsPath = "api/v1/platform/orgs/current/user-groups"

var (
	errUserGroupIdpSyncNeedsGroup = errors.New("idp_sync_enabled can be true only when idp_group_name is set")
	errWorkspaceScopedUserGroup   = errors.New("this is a workspace-scoped user group; langsmith_user_group manages only organization-wide user groups")
)

func NewUserGroupResource() resource.Resource { return &UserGroupResource{} }

type UserGroupResource struct{ client *langsmith.Client }

type userGroupResourceModel struct {
	ID             types.String `tfsdk:"id"`
	OrganizationID types.String `tfsdk:"organization_id"`
	Name           types.String `tfsdk:"name"`
	Description    types.String `tfsdk:"description"`
	IdpGroupName   types.String `tfsdk:"idp_group_name"`
	IdpSyncEnabled types.Bool   `tfsdk:"idp_sync_enabled"`
}

type userGroupAPI struct {
	ID             string  `json:"id"`
	OrganizationID string  `json:"organization_id"`
	WorkspaceID    *string `json:"workspace_id"`
	Name           string  `json:"name"`
	Description    string  `json:"description"`
	IdpGroupName   *string `json:"idp_group_name"`
	IdpSyncEnabled bool    `json:"idp_sync_enabled"`
}

type userGroupCreatePayload struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type userGroupUpdatePayload struct {
	Name           string  `json:"name"`
	Description    string  `json:"description"`
	IdpGroupName   *string `json:"idp_group_name"`
	IdpSyncEnabled bool    `json:"idp_sync_enabled"`
}

func (r *UserGroupResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_user_group"
}

func (r *UserGroupResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	computed := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages an organization-wide LangSmith user group. Members are not managed by this resource: add them in LangSmith or sync them from an identity provider with `idp_group_name` and `idp_sync_enabled`. Deleting the group also deletes its memberships, grants, workspace groups, and attachments. Grant workspace access with `langsmith_user_group_workspace_grant`. Requires an organization with user groups enabled. Import with `<user_group_id>`.",
		Attributes: map[string]schema.Attribute{
			"id":              schema.StringAttribute{Computed: true, PlanModifiers: computed, MarkdownDescription: "User group ID."},
			"organization_id": schema.StringAttribute{Computed: true, PlanModifiers: computed, MarkdownDescription: "Organization ID."},
			"name": schema.StringAttribute{
				Required:            true,
				Validators:          []frameworkvalidator.String{userGroupNameValidator{}},
				MarkdownDescription: "User group name. Must be unique in the organization.",
			},
			"description": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString(""),
				MarkdownDescription: "User group description. Defaults to an empty string.",
			},
			"idp_group_name": schema.StringAttribute{
				Optional:            true,
				Validators:          []frameworkvalidator.String{userGroupNameValidator{}},
				MarkdownDescription: "Name of the SCIM group or SSO groups claim value linked to this user group. Matching is case-sensitive, and each IdP group can be linked to only one user group.",
			},
			"idp_sync_enabled": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				MarkdownDescription: "Whether LangSmith sets the user group's members from `idp_group_name`. Requires `idp_group_name`. Defaults to `false`.",
			},
		},
	}
}

func (r *UserGroupResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config userGroupResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || config.IdpSyncEnabled.IsUnknown() || config.IdpGroupName.IsUnknown() {
		return
	}
	if config.needsIdpGroup() {
		resp.Diagnostics.AddAttributeError(path.Root("idp_sync_enabled"), "Missing IdP Group Name", errUserGroupIdpSyncNeedsGroup.Error())
	}
}

func (r *UserGroupResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *UserGroupResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan userGroupResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if plan.needsIdpGroup() {
		resp.Diagnostics.AddAttributeError(path.Root("idp_sync_enabled"), "Missing IdP Group Name", errUserGroupIdpSyncNeedsGroup.Error())
		return
	}
	created, err := r.createUserGroup(ctx, plan)
	if err != nil {
		resp.Diagnostics.AddError("Unable to Create LangSmith User Group", err.Error())
		return
	}
	if plan.IdpGroupName.IsNull() && !plan.IdpSyncEnabled.ValueBool() {
		resp.Diagnostics.Append(resp.State.Set(ctx, userGroupModelFromAPI(created))...)
		return
	}
	updated, err := r.updateUserGroup(ctx, created.ID, plan)
	if err != nil {
		resp.Diagnostics.Append(resp.State.Set(ctx, userGroupModelFromAPI(created))...)
		resp.Diagnostics.AddError("Unable to Link LangSmith User Group to IdP Group", fmt.Sprintf("Created user group %s, but setting its IdP group failed: %s", created.ID, err))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, userGroupModelFromAPI(updated))...)
}

func (r *UserGroupResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state userGroupResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	group, err := r.readUserGroup(ctx, state.ID.ValueString())
	if err != nil {
		if isLangSmithNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to Read LangSmith User Group", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, userGroupModelFromAPI(group))...)
}

func (r *UserGroupResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state userGroupResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if plan.needsIdpGroup() {
		resp.Diagnostics.AddAttributeError(path.Root("idp_sync_enabled"), "Missing IdP Group Name", errUserGroupIdpSyncNeedsGroup.Error())
		return
	}
	group, err := r.updateUserGroup(ctx, state.ID.ValueString(), plan)
	if err != nil {
		resp.Diagnostics.AddError("Unable to Update LangSmith User Group", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, userGroupModelFromAPI(group))...)
}

func (r *UserGroupResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state userGroupResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !validUserGroupIDs(state.ID.ValueString()) {
		resp.Diagnostics.AddError("Invalid User Group ID", userGroupIDValidator{}.Description(ctx))
		return
	}
	if err := r.client.Delete(ctx, userGroupPath(state.ID.ValueString()), nil, nil); err != nil && !isLangSmithNotFound(err) {
		resp.Diagnostics.AddError("Unable to Delete LangSmith User Group", err.Error())
	}
}

func (r *UserGroupResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !validUserGroupIDs(req.ID) {
		resp.Diagnostics.AddError("Invalid User Group Import ID", "Use the user group UUID in lowercase canonical form.")
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func (r *UserGroupResource) createUserGroup(ctx context.Context, plan userGroupResourceModel) (userGroupAPI, error) {
	if err := plan.validateNames(); err != nil {
		return userGroupAPI{}, err
	}
	var group userGroupAPI
	payload := userGroupCreatePayload{Name: plan.Name.ValueString(), Description: plan.Description.ValueString()}
	if err := r.client.Post(ctx, userGroupsPath, payload, &group, option.WithMaxRetries(0)); err != nil {
		return userGroupAPI{}, err
	}
	if !validUserGroupIDs(group.ID) {
		return userGroupAPI{}, errors.New("LangSmith did not return a valid user group ID")
	}
	return group, nil
}

func (r *UserGroupResource) updateUserGroup(ctx context.Context, id string, plan userGroupResourceModel) (userGroupAPI, error) {
	if !validUserGroupIDs(id) {
		return userGroupAPI{}, fmt.Errorf("expected non-zero UUIDs in lowercase canonical form")
	}
	if err := plan.validateNames(); err != nil {
		return userGroupAPI{}, err
	}
	var group userGroupAPI
	if err := r.client.Patch(ctx, userGroupPath(id), userGroupUpdatePayloadFromModel(plan), &group); err != nil {
		return userGroupAPI{}, err
	}
	return group, nil
}

func (r *UserGroupResource) readUserGroup(ctx context.Context, id string) (userGroupAPI, error) {
	if !validUserGroupIDs(id) {
		return userGroupAPI{}, fmt.Errorf("expected non-zero UUIDs in lowercase canonical form")
	}
	var group userGroupAPI
	if err := r.client.Get(ctx, userGroupPath(id), nil, &group); err != nil {
		return userGroupAPI{}, err
	}
	if group.WorkspaceID != nil {
		return userGroupAPI{}, errWorkspaceScopedUserGroup
	}
	return group, nil
}

func userGroupUpdatePayloadFromModel(plan userGroupResourceModel) userGroupUpdatePayload {
	return userGroupUpdatePayload{
		Name:           plan.Name.ValueString(),
		Description:    plan.Description.ValueString(),
		IdpGroupName:   plan.IdpGroupName.ValueStringPointer(),
		IdpSyncEnabled: plan.IdpSyncEnabled.ValueBool(),
	}
}

func userGroupModelFromAPI(group userGroupAPI) *userGroupResourceModel {
	return &userGroupResourceModel{
		ID:             types.StringValue(group.ID),
		OrganizationID: optionalStringFromValue(group.OrganizationID),
		Name:           types.StringValue(group.Name),
		Description:    types.StringValue(group.Description),
		IdpGroupName:   optionalStringFromPtr(group.IdpGroupName),
		IdpSyncEnabled: types.BoolValue(group.IdpSyncEnabled),
	}
}

func userGroupPath(id string) string { return userGroupsPath + "/" + id }

func (m userGroupResourceModel) needsIdpGroup() bool {
	return m.IdpSyncEnabled.ValueBool() && m.IdpGroupName.IsNull()
}

func validUserGroupIDs(ids ...string) bool {
	for _, id := range ids {
		value, err := uuid.Parse(id)
		if err != nil || value == uuid.Nil || value.String() != id {
			return false
		}
	}
	return true
}

type userGroupIDValidator struct{}

func (userGroupIDValidator) Description(context.Context) string {
	return "Value must be a non-zero UUID in lowercase canonical form."
}
func (v userGroupIDValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (v userGroupIDValidator) ValidateString(ctx context.Context, req frameworkvalidator.StringRequest, resp *frameworkvalidator.StringResponse) {
	if !req.ConfigValue.IsUnknown() && !req.ConfigValue.IsNull() && !validUserGroupIDs(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid UUID", v.Description(ctx))
	}
}

type userGroupNameValidator struct{}

func (userGroupNameValidator) Description(context.Context) string {
	return "Value must be 1–255 characters and cannot have leading or trailing whitespace."
}
func (v userGroupNameValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (v userGroupNameValidator) ValidateString(ctx context.Context, req frameworkvalidator.StringRequest, resp *frameworkvalidator.StringResponse) {
	if req.ConfigValue.IsUnknown() || req.ConfigValue.IsNull() {
		return
	}
	if !validUserGroupName(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid Name", v.Description(ctx))
	}
}

func validUserGroupName(value string) bool {
	return value != "" && value == strings.TrimSpace(value) && utf8.RuneCountInString(value) <= 255
}

func (m userGroupResourceModel) validateNames() error {
	if !validUserGroupName(m.Name.ValueString()) || (!m.IdpGroupName.IsNull() && !validUserGroupName(m.IdpGroupName.ValueString())) {
		return errors.New(userGroupNameValidator{}.Description(context.Background()))
	}
	return nil
}
