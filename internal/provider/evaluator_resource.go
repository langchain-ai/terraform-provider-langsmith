package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/langchain-ai/langsmith-go"
)

var (
	_ resource.Resource                = &EvaluatorResource{}
	_ resource.ResourceWithImportState = &EvaluatorResource{}
	_ resource.ResourceWithModifyPlan  = &EvaluatorResource{}
)

const (
	evaluatorTypeLLM  = "llm"
	evaluatorTypeCode = "code"
)

// codeEvaluatorInputs are the values the API accepts for code_evaluator_input.
var codeEvaluatorInputs = []string{"thread", "all_messages", "human_ai_pairs", "first_human_last_ai", "trajectory"}

// The API trims secret names, so a padded name would come back different
// from the plan and fail the apply after the write succeeded.
var trimmedSecretName = regexp.MustCompile(`^\S(.*\S)?$`)

func NewEvaluatorResource() resource.Resource {
	return &EvaluatorResource{}
}

type EvaluatorResource struct {
	client *langsmith.Client
}

type evaluatorModel struct {
	ID                      types.String        `tfsdk:"id"`
	WorkspaceID             types.String        `tfsdk:"workspace_id"`
	Name                    types.String        `tfsdk:"name"`
	Type                    types.String        `tfsdk:"type"`
	LLMEvaluator            *llmEvaluatorModel  `tfsdk:"llm_evaluator"`
	CodeEvaluator           *codeEvaluatorModel `tfsdk:"code_evaluator"`
	FeedbackKeys            types.List          `tfsdk:"feedback_keys"`
	DeleteRunRulesOnDestroy types.Bool          `tfsdk:"delete_run_rules_on_destroy"`
	CreatedAt               types.String        `tfsdk:"created_at"`
	UpdatedAt               types.String        `tfsdk:"updated_at"`
}

type llmEvaluatorModel struct {
	PromptRepoHandle      types.String `tfsdk:"prompt_repo_handle"`
	VariableMappingJSON   types.String `tfsdk:"variable_mapping_json"`
	CommitHashOrTag       types.String `tfsdk:"commit_hash_or_tag"`
	UseCorrectionsDataset types.Bool   `tfsdk:"use_corrections_dataset"`
	NumFewShotExamples    types.Int64  `tfsdk:"num_few_shot_examples"`
}

type codeEvaluatorModel struct {
	Code                    types.String `tfsdk:"code"`
	Language                types.String `tfsdk:"language"`
	AdvancedFeaturesEnabled types.Bool   `tfsdk:"advanced_features_enabled"`
	Dependencies            types.String `tfsdk:"dependencies"`
	CodeEvaluatorInput      types.String `tfsdk:"code_evaluator_input"`
	WorkspaceSecretsKeys    types.Set    `tfsdk:"workspace_secrets_keys"`
}

type evaluatorAPI struct {
	ID            string            `json:"id,omitempty"`
	Name          string            `json:"name"`
	Type          string            `json:"type"`
	FeedbackKeys  []string          `json:"feedback_keys,omitempty"`
	LLMEvaluator  *llmEvaluatorAPI  `json:"llm_evaluator,omitempty"`
	CodeEvaluator *codeEvaluatorAPI `json:"code_evaluator,omitempty"`
	CreatedAt     string            `json:"created_at,omitempty"`
	UpdatedAt     string            `json:"updated_at,omitempty"`
}

type llmEvaluatorAPI struct {
	PromptRepoHandle      *string          `json:"prompt_repo_handle,omitempty"`
	VariableMapping       *json.RawMessage `json:"variable_mapping,omitempty"`
	CommitHashOrTag       *string          `json:"commit_hash_or_tag,omitempty"`
	UseCorrectionsDataset *bool            `json:"use_corrections_dataset,omitempty"`
	NumFewShotExamples    *int64           `json:"num_few_shot_examples,omitempty"`
}

type codeEvaluatorAPI struct {
	Code                    string   `json:"code"`
	Language                string   `json:"language,omitempty"`
	AdvancedFeaturesEnabled *bool    `json:"advanced_features_enabled,omitempty"`
	Dependencies            *string  `json:"dependencies,omitempty"`
	CodeEvaluatorInput      *string  `json:"code_evaluator_input,omitempty"`
	WorkspaceSecretsKeys    []string `json:"workspace_secrets_keys,omitempty"`
}

type createEvaluatorRequest struct {
	Name          string            `json:"name"`
	Type          string            `json:"type"`
	LLMEvaluator  *llmEvaluatorAPI  `json:"llm_evaluator,omitempty"`
	CodeEvaluator *codeEvaluatorAPI `json:"code_evaluator,omitempty"`
}

type updateEvaluatorRequest struct {
	Name         *string          `json:"name,omitempty"`
	LLMEvaluator *llmEvaluatorAPI `json:"llm_evaluator,omitempty"`
	// A map so a field removed from config can be sent as null (or []) to
	// clear it, while fields never configured stay omitted.
	CodeEvaluator map[string]any `json:"code_evaluator,omitempty"`
}

type evaluatorEnvelope struct {
	Evaluator evaluatorAPI `json:"evaluator"`
}

func (r *EvaluatorResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_evaluator"
}

func (r *EvaluatorResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages a LangSmith evaluator (LLM-as-judge or code).",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
				MarkdownDescription: "Evaluator ID.",
			},
			"workspace_id": schema.StringAttribute{
				Optional:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
				MarkdownDescription: "LangSmith workspace (tenant) ID that owns this evaluator. When unset, the resource uses the workspace configured on the provider block.",
			},
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Evaluator name.",
			},
			"type": schema.StringAttribute{
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
				MarkdownDescription: "Evaluator type: `llm` or `code`. Cannot be changed after creation.",
			},
			"llm_evaluator": schema.SingleNestedAttribute{
				Optional:            true,
				MarkdownDescription: "LLM-as-judge configuration. Required when `type = \"llm\"`.",
				Attributes: map[string]schema.Attribute{
					"prompt_repo_handle": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Prompt Hub repo handle (e.g. `owner/prompt`).",
					},
					"variable_mapping_json": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "JSON-encoded `{prompt_var: run_field_path}` mapping.",
					},
					"commit_hash_or_tag": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Prompt commit hash or tag.",
					},
					"use_corrections_dataset": schema.BoolAttribute{
						Optional:            true,
						MarkdownDescription: "Whether the evaluator's run rules should write to a corrections dataset.",
					},
					"num_few_shot_examples": schema.Int64Attribute{
						Optional:            true,
						MarkdownDescription: "Number of few-shot examples to include from the corrections dataset.",
					},
				},
			},
			"code_evaluator": schema.SingleNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Code evaluator configuration. Required when `type = \"code\"`.",
				Attributes: map[string]schema.Attribute{
					"code": schema.StringAttribute{
						Required:            true,
						MarkdownDescription: "Evaluator source code.",
					},
					"language": schema.StringAttribute{
						Optional:            true,
						Computed:            true,
						MarkdownDescription: "Source language: `python` (default) or `javascript`.",
					},
					"advanced_features_enabled": schema.BoolAttribute{
						Optional:            true,
						MarkdownDescription: "Run the evaluator in a sandbox with network access. Required for `dependencies`, `code_evaluator_input` and `workspace_secrets_keys`. The workspace must have sandbox code evaluators enabled; the API rejects this field otherwise, even when false.",
					},
					"dependencies": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Packages to install: a pip requirements file for Python, or a `package.json` for JavaScript. At most 30 entries. Changing it rebuilds the evaluator's sandbox.",
					},
					"code_evaluator_input": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "What a grouped run rule passes the evaluator. `thread`, `all_messages`, `human_ai_pairs` and `first_human_last_ai` are for run rules with `group_by = \"thread_id\"`, which require one of them. `trajectory` is for trajectory rules. Leave unset for evaluators that score single runs.",
						Validators:          []validator.String{oneOfStringValidator{values: codeEvaluatorInputs}},
					},
					"workspace_secrets_keys": schema.SetAttribute{
						Optional:    true,
						ElementType: types.StringType,
						Validators: []validator.Set{setvalidator.ValueStringsAre(
							stringvalidator.RegexMatches(trimmedSecretName, "must be non-empty with no leading or trailing whitespace"),
						)},
						MarkdownDescription: "Names of workspace secrets the evaluator may use. The sandbox adds each secret as a header on requests to that secret's allowed hosts; the evaluator code never sees the value.",
					},
				},
			},
			"feedback_keys": schema.ListAttribute{
				Computed:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "Feedback keys this evaluator emits, populated by the API.",
			},
			"delete_run_rules_on_destroy": schema.BoolAttribute{
				Optional:            true,
				MarkdownDescription: "When true, `terraform destroy` will cascade-delete any run rules that reference this evaluator. Defaults to false, in which case destroy fails with HTTP 409 if rules still exist.",
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
				MarkdownDescription: "Creation timestamp.",
			},
			"updated_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Last update timestamp.",
			},
		},
	}
}

// ModifyPlan rejects sandbox-only fields without
// advanced_features_enabled = true. It checks the plan rather than the config
// so a flag kept from state by ignore_changes counts. Unknown values are
// skipped; the apply-time check covers them.
//
// For an existing evaluator it only warns: Terraform plans a replacement
// against the old state first, where ignore_changes can still hold the old
// flag, and an error there would stop the replacement pass.
func (r *EvaluatorResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	report := resp.Diagnostics.AddAttributeError
	if !req.State.Raw.IsNull() {
		report = resp.Diagnostics.AddAttributeWarning
	}
	codePath := path.Root("code_evaluator")
	var advanced types.Bool
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, codePath.AtName("advanced_features_enabled"), &advanced)...)
	if resp.Diagnostics.HasError() || advanced.IsUnknown() || advanced.ValueBool() {
		return
	}
	for _, name := range []string{"dependencies", "code_evaluator_input"} {
		var value types.String
		resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, codePath.AtName(name), &value)...)
		if !value.IsNull() && !value.IsUnknown() {
			report(codePath.AtName(name), "Sandbox setting requires advanced features",
				fmt.Sprintf("`code_evaluator.%s` requires `code_evaluator.advanced_features_enabled = true`.", name))
		}
	}
	var keys types.Set
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, codePath.AtName("workspace_secrets_keys"), &keys)...)
	if !keys.IsNull() && !keys.IsUnknown() && len(keys.Elements()) > 0 {
		report(codePath.AtName("workspace_secrets_keys"), "Sandbox setting requires advanced features",
			"`code_evaluator.workspace_secrets_keys` requires `code_evaluator.advanced_features_enabled = true`.")
	}
}

func (r *EvaluatorResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *EvaluatorResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan evaluatorModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	payload, err := createEvaluatorPayloadFromModel(ctx, plan)
	if err != nil {
		resp.Diagnostics.AddError("Invalid LangSmith Evaluator", err.Error())
		return
	}

	var result evaluatorEnvelope
	if err := r.client.Post(ctx, evaluatorCollectionPath(), payload, &result, workspaceOpts(plan.WorkspaceID)...); err != nil {
		resp.Diagnostics.AddError("Unable to Create LangSmith Evaluator", err.Error())
		return
	}
	if result.Evaluator.ID == "" {
		resp.Diagnostics.AddError("Unable to Create LangSmith Evaluator", "LangSmith did not return an evaluator ID.")
		return
	}

	next, diags := modelFromEvaluatorAPI(ctx, result.Evaluator, plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
}

func (r *EvaluatorResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state evaluatorModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var result evaluatorAPI
	if err := r.client.Get(ctx, evaluatorResourcePath(state.ID.ValueString()), nil, &result, workspaceOpts(state.WorkspaceID)...); err != nil {
		if isLangSmithNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to Read LangSmith Evaluator", err.Error())
		return
	}

	next, diags := modelFromEvaluatorAPI(ctx, result, state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
}

func (r *EvaluatorResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan evaluatorModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	var state evaluatorModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if plan.ID.IsNull() || plan.ID.IsUnknown() {
		plan.ID = state.ID
	}

	payload, err := updateEvaluatorPayloadFromModel(ctx, plan, state)
	if err != nil {
		resp.Diagnostics.AddError("Invalid LangSmith Evaluator", err.Error())
		return
	}

	var result evaluatorEnvelope
	if err := r.client.Patch(ctx, evaluatorResourcePath(plan.ID.ValueString()), payload, &result, workspaceOpts(plan.WorkspaceID)...); err != nil {
		resp.Diagnostics.AddError("Unable to Update LangSmith Evaluator", err.Error())
		return
	}

	next, diags := modelFromEvaluatorAPI(ctx, result.Evaluator, plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
}

func (r *EvaluatorResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state evaluatorModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	path := evaluatorResourcePath(state.ID.ValueString())
	if state.DeleteRunRulesOnDestroy.ValueBool() {
		path += "?delete_run_rules=true"
	}

	if err := r.client.Delete(ctx, path, nil, nil, workspaceOpts(state.WorkspaceID)...); err != nil {
		if isLangSmithNotFound(err) {
			return
		}
		resp.Diagnostics.AddError("Unable to Delete LangSmith Evaluator", err.Error())
		return
	}
}

func (r *EvaluatorResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}

func createEvaluatorPayloadFromModel(ctx context.Context, data evaluatorModel) (createEvaluatorRequest, error) {
	evalType := data.Type.ValueString()
	switch evalType {
	case evaluatorTypeLLM:
		if data.LLMEvaluator == nil {
			return createEvaluatorRequest{}, fmt.Errorf("`llm_evaluator` block is required when type is %q", evaluatorTypeLLM)
		}
		if data.CodeEvaluator != nil {
			return createEvaluatorRequest{}, fmt.Errorf("`code_evaluator` block is not allowed when type is %q", evaluatorTypeLLM)
		}
		llm, err := llmEvaluatorAPIFromModel(*data.LLMEvaluator)
		if err != nil {
			return createEvaluatorRequest{}, err
		}
		return createEvaluatorRequest{
			Name:         data.Name.ValueString(),
			Type:         evalType,
			LLMEvaluator: llm,
		}, nil
	case evaluatorTypeCode:
		if data.CodeEvaluator == nil {
			return createEvaluatorRequest{}, fmt.Errorf("`code_evaluator` block is required when type is %q", evaluatorTypeCode)
		}
		if data.LLMEvaluator != nil {
			return createEvaluatorRequest{}, fmt.Errorf("`llm_evaluator` block is not allowed when type is %q", evaluatorTypeCode)
		}
		code, err := codeEvaluatorAPIFromModel(ctx, *data.CodeEvaluator)
		if err != nil {
			return createEvaluatorRequest{}, err
		}
		return createEvaluatorRequest{
			Name:          data.Name.ValueString(),
			Type:          evalType,
			CodeEvaluator: code,
		}, nil
	default:
		return createEvaluatorRequest{}, fmt.Errorf("invalid evaluator type %q (must be %q or %q)", evalType, evaluatorTypeLLM, evaluatorTypeCode)
	}
}

func updateEvaluatorPayloadFromModel(ctx context.Context, data, previous evaluatorModel) (updateEvaluatorRequest, error) {
	out := updateEvaluatorRequest{}
	if !data.Name.IsNull() && !data.Name.IsUnknown() {
		v := data.Name.ValueString()
		out.Name = &v
	}
	switch data.Type.ValueString() {
	case evaluatorTypeLLM:
		if data.LLMEvaluator == nil {
			return updateEvaluatorRequest{}, fmt.Errorf("`llm_evaluator` block is required when type is %q", evaluatorTypeLLM)
		}
		llm, err := llmEvaluatorAPIFromModel(*data.LLMEvaluator)
		if err != nil {
			return updateEvaluatorRequest{}, err
		}
		out.LLMEvaluator = llm
	case evaluatorTypeCode:
		if data.CodeEvaluator == nil {
			return updateEvaluatorRequest{}, fmt.Errorf("`code_evaluator` block is required when type is %q", evaluatorTypeCode)
		}
		code, err := codeEvaluatorUpdateFromModel(ctx, *data.CodeEvaluator, previous.CodeEvaluator)
		if err != nil {
			return updateEvaluatorRequest{}, err
		}
		out.CodeEvaluator = code
	}
	return out, nil
}

func llmEvaluatorAPIFromModel(data llmEvaluatorModel) (*llmEvaluatorAPI, error) {
	out := &llmEvaluatorAPI{}
	if value := stringPtr(data.PromptRepoHandle); value != nil {
		out.PromptRepoHandle = value
	}
	if value := stringPtr(data.CommitHashOrTag); value != nil {
		out.CommitHashOrTag = value
	}
	if !data.UseCorrectionsDataset.IsNull() && !data.UseCorrectionsDataset.IsUnknown() {
		v := data.UseCorrectionsDataset.ValueBool()
		out.UseCorrectionsDataset = &v
	}
	if !data.NumFewShotExamples.IsNull() && !data.NumFewShotExamples.IsUnknown() {
		v := data.NumFewShotExamples.ValueInt64()
		out.NumFewShotExamples = &v
	}
	if value := stringPtr(data.VariableMappingJSON); value != nil {
		canonical, err := canonicalJSONObject(*value, "variable_mapping_json")
		if err != nil {
			return nil, err
		}
		raw := json.RawMessage(canonical)
		out.VariableMapping = &raw
	}
	return out, nil
}

func codeEvaluatorAPIFromModel(ctx context.Context, data codeEvaluatorModel) (*codeEvaluatorAPI, error) {
	out := &codeEvaluatorAPI{Code: data.Code.ValueString()}
	if value := stringValue(data.Language); value != "" {
		out.Language = value
	}
	// Send advanced fields only when configured: workspaces without sandbox
	// evaluators reject them even as false or null.
	out.AdvancedFeaturesEnabled = boolPtr(data.AdvancedFeaturesEnabled)
	out.Dependencies = stringPtr(data.Dependencies)
	out.CodeEvaluatorInput = stringPtr(data.CodeEvaluatorInput)
	keys, err := setStrings(ctx, data.WorkspaceSecretsKeys)
	if err != nil {
		return nil, err
	}
	out.WorkspaceSecretsKeys = keys
	if err := validateCodeEvaluatorAdvanced(out); err != nil {
		return nil, err
	}
	return out, nil
}

// codeEvaluatorUpdateFromModel builds the PATCH body. A field set in config
// is sent; a field set before but removed from config is sent as its cleared
// value; a field never set is omitted.
func codeEvaluatorUpdateFromModel(ctx context.Context, data codeEvaluatorModel, previous *codeEvaluatorModel) (map[string]any, error) {
	code, err := codeEvaluatorAPIFromModel(ctx, data)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"code": code.Code}
	if code.Language != "" {
		out["language"] = code.Language
	}
	var prev codeEvaluatorModel
	if previous != nil {
		prev = *previous
	}
	wasSet := func(v interface{ IsNull() bool }) bool { return previous != nil && !v.IsNull() }

	if code.AdvancedFeaturesEnabled != nil {
		out["advanced_features_enabled"] = *code.AdvancedFeaturesEnabled
	} else if wasSet(prev.AdvancedFeaturesEnabled) {
		out["advanced_features_enabled"] = false
	}
	if code.Dependencies != nil {
		out["dependencies"] = *code.Dependencies
	} else if wasSet(prev.Dependencies) {
		out["dependencies"] = nil
	}
	if code.CodeEvaluatorInput != nil {
		out["code_evaluator_input"] = *code.CodeEvaluatorInput
	} else if wasSet(prev.CodeEvaluatorInput) {
		out["code_evaluator_input"] = nil
	}
	if code.WorkspaceSecretsKeys != nil {
		out["workspace_secrets_keys"] = code.WorkspaceSecretsKeys
	} else if wasSet(prev.WorkspaceSecretsKeys) {
		out["workspace_secrets_keys"] = []string{}
	}
	return out, nil
}

func validateCodeEvaluatorAdvanced(code *codeEvaluatorAPI) error {
	if code.AdvancedFeaturesEnabled != nil && *code.AdvancedFeaturesEnabled {
		return nil
	}
	for _, field := range []struct {
		name string
		set  bool
	}{
		{"dependencies", code.Dependencies != nil},
		{"code_evaluator_input", code.CodeEvaluatorInput != nil},
		{"workspace_secrets_keys", len(code.WorkspaceSecretsKeys) > 0},
	} {
		if field.set {
			return fmt.Errorf("`code_evaluator.%s` requires `code_evaluator.advanced_features_enabled = true`", field.name)
		}
	}
	return nil
}

// setStrings returns nil for a null, unknown or empty set.
func setStrings(ctx context.Context, value types.Set) ([]string, error) {
	if value.IsNull() || value.IsUnknown() {
		return nil, nil
	}
	var out []string
	if diags := value.ElementsAs(ctx, &out, false); diags.HasError() {
		return nil, fmt.Errorf("invalid string set: %v", diags)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func modelFromEvaluatorAPI(ctx context.Context, api evaluatorAPI, previous evaluatorModel) (evaluatorModel, diag.Diagnostics) {
	var diags diag.Diagnostics
	next := previous
	next.ID = types.StringValue(api.ID)
	next.Name = types.StringValue(api.Name)
	next.Type = types.StringValue(api.Type)
	next.CreatedAt = optionalStringFromValue(api.CreatedAt)
	next.UpdatedAt = optionalStringFromValue(api.UpdatedAt)

	keys := api.FeedbackKeys
	if keys == nil {
		keys = []string{}
	}
	feedbackList, d := types.ListValueFrom(ctx, types.StringType, keys)
	diags.Append(d...)
	next.FeedbackKeys = feedbackList

	if api.LLMEvaluator != nil {
		mapping := types.StringNull()
		if api.LLMEvaluator.VariableMapping != nil {
			raw := string(*api.LLMEvaluator.VariableMapping)
			canonical, err := canonicalJSONObject(raw, "variable_mapping")
			if err == nil {
				mapping = types.StringValue(canonical)
			} else {
				// Don't silently drop to null — that would surface as a
				// perpetual diff vs. the configured value. Surface the parse
				// failure and persist the raw API value so the operator can
				// reconcile it.
				diags.AddWarning(
					"Unable to canonicalize LangSmith evaluator variable_mapping",
					fmt.Sprintf("Persisting the raw API value as-is: %s", err),
				)
				mapping = types.StringValue(raw)
			}
		}
		next.LLMEvaluator = &llmEvaluatorModel{
			PromptRepoHandle:      optionalStringFromPtr(api.LLMEvaluator.PromptRepoHandle),
			VariableMappingJSON:   mapping,
			CommitHashOrTag:       optionalStringFromPtr(api.LLMEvaluator.CommitHashOrTag),
			UseCorrectionsDataset: optionalBoolFromPtr(api.LLMEvaluator.UseCorrectionsDataset),
			NumFewShotExamples:    optionalIntFromPtr(api.LLMEvaluator.NumFewShotExamples),
		}
	} else {
		next.LLMEvaluator = nil
	}

	if api.CodeEvaluator != nil {
		code, d := codeEvaluatorModelFromAPI(ctx, *api.CodeEvaluator, previous.CodeEvaluator)
		diags.Append(d...)
		next.CodeEvaluator = code
	} else {
		next.CodeEvaluator = nil
	}

	return next, diags
}

func evaluatorCollectionPath() string {
	return "api/v1/platform/evaluators"
}

func evaluatorResourcePath(id string) string {
	return "api/v1/platform/evaluators/" + id
}

// codeEvaluatorModelFromAPI maps the API's code evaluator into state. The API
// reports false, "" and [] for unset advanced fields; those stay null in
// state unless the config set them, so an unconfigured field shows no diff.
func codeEvaluatorModelFromAPI(ctx context.Context, api codeEvaluatorAPI, previous *codeEvaluatorModel) (*codeEvaluatorModel, diag.Diagnostics) {
	var prev codeEvaluatorModel
	if previous != nil {
		prev = *previous
	} else {
		prev = codeEvaluatorModel{
			AdvancedFeaturesEnabled: types.BoolNull(),
			Dependencies:            types.StringNull(),
			CodeEvaluatorInput:      types.StringNull(),
			WorkspaceSecretsKeys:    types.SetNull(types.StringType),
		}
	}
	out := &codeEvaluatorModel{
		Code:     types.StringValue(api.Code),
		Language: types.StringValue(api.Language),
	}

	advanced := api.AdvancedFeaturesEnabled != nil && *api.AdvancedFeaturesEnabled
	if advanced || !prev.AdvancedFeaturesEnabled.IsNull() {
		out.AdvancedFeaturesEnabled = types.BoolValue(advanced)
	} else {
		out.AdvancedFeaturesEnabled = types.BoolNull()
	}

	out.Dependencies = types.StringNull()
	if api.Dependencies != nil && (*api.Dependencies != "" || !prev.Dependencies.IsNull()) {
		out.Dependencies = types.StringValue(*api.Dependencies)
	}

	out.CodeEvaluatorInput = types.StringNull()
	if api.CodeEvaluatorInput != nil && *api.CodeEvaluatorInput != "" {
		out.CodeEvaluatorInput = types.StringValue(*api.CodeEvaluatorInput)
	}

	var diags diag.Diagnostics
	if len(api.WorkspaceSecretsKeys) > 0 || !prev.WorkspaceSecretsKeys.IsNull() {
		keys := api.WorkspaceSecretsKeys
		if keys == nil {
			keys = []string{}
		}
		set, d := types.SetValueFrom(ctx, types.StringType, keys)
		diags.Append(d...)
		out.WorkspaceSecretsKeys = set
	} else {
		out.WorkspaceSecretsKeys = types.SetNull(types.StringType)
	}
	return out, diags
}
