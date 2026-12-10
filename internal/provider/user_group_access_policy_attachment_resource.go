package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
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
	_ resource.Resource                = &UserGroupAccessPolicyAttachmentResource{}
	_ resource.ResourceWithImportState = &UserGroupAccessPolicyAttachmentResource{}
)

func NewUserGroupAccessPolicyAttachmentResource() resource.Resource {
	return &UserGroupAccessPolicyAttachmentResource{}
}

type UserGroupAccessPolicyAttachmentResource struct{ client *langsmith.Client }

type userGroupAccessPolicyAttachmentModel struct {
	ID             types.String `tfsdk:"id"`
	UserGroupID    types.String `tfsdk:"user_group_id"`
	AccessPolicyID types.String `tfsdk:"access_policy_id"`
	WorkspaceID    types.String `tfsdk:"workspace_id"`
}

type userGroupAccessPolicyAttachmentPayload struct {
	AccessPolicyID string  `json:"access_policy_id"`
	WorkspaceID    *string `json:"workspace_id,omitempty"`
}

func (r *UserGroupAccessPolicyAttachmentResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_user_group_access_policy_attachment"
}

func (r *UserGroupAccessPolicyAttachmentResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Attaches an access policy directly to a user group. Changes replace the attachment. Requires User Groups and ABAC. For organization-wide groups, omit `workspace_id` to attach the policy in every workspace the group can access. For a workspace-specific attachment, the group must already have access to that workspace and the caller must be a member with the required permissions. Organization service keys cannot manage workspace-specific attachments. Remove workspace-specific attachments before deleting the workspace. If the workspace was already soft-deleted, Terraform can no longer see the grant and LangSmith rejects direct detach. For an organization-wide group, use a credential with `organization:user-groups:manage-grants` to call `DELETE /api/v1/platform/orgs/current/user-groups/{user_group_id}/workspaces/{workspace_id}` outside Terraform. This removes the obsolete grant and cascades deletion to its workspace-specific attachments and child group. Remove the obsolete declarations and refresh Terraform. A workspace-scoped child group is deleted with its parent group’s grant; do not use a fixed child group ID if the grant may be replaced. Import with `<user_group_id>/<access_policy_id>` or `<user_group_id>/<access_policy_id>/<workspace_id>`.",
		Attributes: map[string]schema.Attribute{
			"id":               schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}, MarkdownDescription: "Synthetic attachment ID."},
			"user_group_id":    schema.StringAttribute{Required: true, PlanModifiers: replace, Validators: []frameworkvalidator.String{userGroupIDValidator{}}, MarkdownDescription: "User group ID."},
			"access_policy_id": schema.StringAttribute{Required: true, PlanModifiers: replace, Validators: []frameworkvalidator.String{userGroupIDValidator{}}, MarkdownDescription: "Access policy ID."},
			"workspace_id":     schema.StringAttribute{Optional: true, PlanModifiers: replace, Validators: []frameworkvalidator.String{userGroupIDValidator{}}, MarkdownDescription: "Limits the policy to this workspace. Omission means all workspaces the organization-wide group can access, regardless of the provider workspace setting."},
		},
	}
}

func (r *UserGroupAccessPolicyAttachmentResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *UserGroupAccessPolicyAttachmentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan userGroupAccessPolicyAttachmentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.attach(ctx, plan); err != nil {
		resp.Diagnostics.AddError("Unable to Attach LangSmith Access Policy", err.Error())
		return
	}
	plan.ID = types.StringValue(plan.attachmentID())
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *UserGroupAccessPolicyAttachmentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state userGroupAccessPolicyAttachmentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	attached, err := r.isAttached(ctx, state)
	if err != nil {
		if isLangSmithNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to Read LangSmith Access Policy Attachment", err.Error())
		return
	}
	if !attached {
		resp.State.RemoveResource(ctx)
	}
}

func (r *UserGroupAccessPolicyAttachmentResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Unable to Update LangSmith Access Policy Attachment", "Access policy attachments are replace-only; all configurable attributes require replacement.")
}

func (r *UserGroupAccessPolicyAttachmentResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state userGroupAccessPolicyAttachmentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.detach(ctx, state); err != nil && !isLangSmithNotFound(err) {
		resp.Diagnostics.AddError("Unable to Detach LangSmith Access Policy", err.Error())
	}
}

func (r *UserGroupAccessPolicyAttachmentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	if len(parts) < 2 || len(parts) > 3 || !validUserGroupIDs(parts...) {
		resp.Diagnostics.AddError("Invalid User Group Access Policy Attachment Import ID", "Use <user_group_id>/<access_policy_id> or <user_group_id>/<access_policy_id>/<workspace_id> with lowercase UUIDs.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("user_group_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("access_policy_id"), parts[1])...)
	if len(parts) == 3 {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), parts[2])...)
	}
}

func (m userGroupAccessPolicyAttachmentModel) attachmentID() string {
	id := m.UserGroupID.ValueString() + "/" + m.AccessPolicyID.ValueString()
	if !m.WorkspaceID.IsNull() {
		id += "/" + m.WorkspaceID.ValueString()
	}
	return id
}

func (m userGroupAccessPolicyAttachmentModel) validateIDs() error {
	if !validUserGroupIDs(m.UserGroupID.ValueString(), m.AccessPolicyID.ValueString()) ||
		(!m.WorkspaceID.IsNull() && !validUserGroupIDs(m.WorkspaceID.ValueString())) {
		return fmt.Errorf("user_group_id, access_policy_id, and workspace_id (when set) must be non-zero UUIDs in lowercase canonical form")
	}
	return nil
}

func (m userGroupAccessPolicyAttachmentModel) policiesPath() string {
	return userGroupPath(m.UserGroupID.ValueString()) + "/access-policies"
}

func (r *UserGroupAccessPolicyAttachmentResource) attach(ctx context.Context, plan userGroupAccessPolicyAttachmentModel) error {
	if err := plan.validateIDs(); err != nil {
		return err
	}
	if plan.WorkspaceID.IsNull() {
		var group userGroupAPI
		if err := r.client.Get(ctx, userGroupPath(plan.UserGroupID.ValueString()), nil, &group); err != nil {
			return err
		}
		if group.WorkspaceID != nil {
			return fmt.Errorf("workspace_id must be set when attaching a policy to a workspace-scoped user group")
		}
	}
	payload := userGroupAccessPolicyAttachmentPayload{AccessPolicyID: plan.AccessPolicyID.ValueString(), WorkspaceID: plan.WorkspaceID.ValueStringPointer()}
	var response *http.Response
	var body []byte
	if err := r.client.Post(ctx, plan.policiesPath(), payload, &body, option.WithMaxRetries(0), option.WithResponseInto(&response)); err != nil {
		return err
	}
	if response == nil {
		return fmt.Errorf("LangSmith did not return an HTTP response when attaching the policy")
	}
	if response.StatusCode != http.StatusCreated {
		if response.StatusCode == http.StatusOK {
			return fmt.Errorf("policy is already attached in this scope; import it instead, or disable create_before_destroy for replacement")
		}
		return fmt.Errorf("LangSmith returned HTTP %d instead of 201 Created when attaching the policy", response.StatusCode)
	}
	return nil
}

func (r *UserGroupAccessPolicyAttachmentResource) isAttached(ctx context.Context, state userGroupAccessPolicyAttachmentModel) (bool, error) {
	if err := state.validateIDs(); err != nil {
		return false, err
	}
	params := url.Values{"page_size": {"100"}}
	seen := map[string]bool{}
	for {
		var page struct {
			Items []struct {
				ID          string  `json:"id"`
				WorkspaceID *string `json:"workspace_id"`
			} `json:"items"`
			NextCursor string `json:"next_cursor"`
		}
		if err := r.client.Get(ctx, state.policiesPath()+"?"+params.Encode(), nil, &page); err != nil {
			return false, err
		}
		for _, item := range page.Items {
			if strings.EqualFold(item.ID, state.AccessPolicyID.ValueString()) &&
				((item.WorkspaceID == nil && state.WorkspaceID.IsNull()) ||
					(item.WorkspaceID != nil && !state.WorkspaceID.IsNull() && strings.EqualFold(*item.WorkspaceID, state.WorkspaceID.ValueString()))) {
				return true, nil
			}
		}
		if page.NextCursor == "" {
			return false, nil
		}
		if seen[page.NextCursor] {
			return false, fmt.Errorf("LangSmith returned a repeated user group access policy page cursor")
		}
		seen[page.NextCursor] = true
		params.Set("cursor", page.NextCursor)
	}
}

func (r *UserGroupAccessPolicyAttachmentResource) detach(ctx context.Context, state userGroupAccessPolicyAttachmentModel) error {
	if err := state.validateIDs(); err != nil {
		return err
	}
	endpoint := state.policiesPath() + "/" + state.AccessPolicyID.ValueString()
	if !state.WorkspaceID.IsNull() {
		endpoint += "?" + url.Values{"workspace_id": {state.WorkspaceID.ValueString()}}.Encode()
	}
	return r.client.Delete(ctx, endpoint, nil, nil)
}
