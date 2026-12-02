package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/langchain-ai/langsmith-go"
)

var (
	_ resource.Resource                     = &modelPriceResource{}
	_ resource.ResourceWithConfigure        = &modelPriceResource{}
	_ resource.ResourceWithImportState      = &modelPriceResource{}
	_ resource.ResourceWithConfigValidators = &modelPriceResource{}
)

const (
	modelPriceWorkspacePath    = "api/v1/model-price-map"
	modelPriceOrganizationPath = "api/v1/orgs/current/model-price-map"

	modelPriceScopeWorkspace    = "workspace"
	modelPriceScopeOrganization = "organization"

	// The API stores prompt_cost and completion_cost as DECIMAL(18, 12).
	modelPriceCostScale         = 12
	modelPriceCostIntegerDigits = 6

	// Precision Terraform uses when it parses a decimal number.
	modelPriceNumberPrecision = 512
)

var modelPriceDefaultMatchPath = []string{"model", "model_name", "model_id", "model_path", "endpoint_name"}

func NewModelPriceResource() resource.Resource { return &modelPriceResource{} }

type modelPriceResource struct{ client *langsmith.Client }

type modelPriceModel struct {
	ID                    types.String `tfsdk:"id"`
	Scope                 types.String `tfsdk:"scope"`
	WorkspaceID           types.String `tfsdk:"workspace_id"`
	OrganizationID        types.String `tfsdk:"organization_id"`
	Name                  types.String `tfsdk:"name"`
	MatchPattern          types.String `tfsdk:"match_pattern"`
	MatchPath             types.List   `tfsdk:"match_path"`
	ModelProvider         types.String `tfsdk:"model_provider"`
	StartTime             types.String `tfsdk:"start_time"`
	PromptCost            types.Number `tfsdk:"prompt_cost"`
	CompletionCost        types.Number `tfsdk:"completion_cost"`
	PromptCostDetails     types.Map    `tfsdk:"prompt_cost_details"`
	CompletionCostDetails types.Map    `tfsdk:"completion_cost_details"`
	PromptTokensAbove     types.Int64  `tfsdk:"prompt_tokens_above"`
}

type modelPriceAPI struct {
	ID                    string                 `json:"id"`
	Name                  string                 `json:"name"`
	Scope                 string                 `json:"scope"`
	OrganizationID        *string                `json:"organization_id"`
	MatchPattern          string                 `json:"match_pattern"`
	MatchPath             []string               `json:"match_path"`
	Provider              *string                `json:"provider"`
	StartTime             *string                `json:"start_time"`
	PromptCost            json.Number            `json:"prompt_cost"`
	CompletionCost        json.Number            `json:"completion_cost"`
	PromptCostDetails     map[string]json.Number `json:"prompt_cost_details"`
	CompletionCostDetails map[string]json.Number `json:"completion_cost_details"`
	PromptTokensAbove     *int64                 `json:"prompt_tokens_above"`
}

// modelPriceRequest is the full entry: PUT replaces every field, so a null
// here resets the field to its server default.
type modelPriceRequest struct {
	Name                  string            `json:"name"`
	MatchPattern          string            `json:"match_pattern"`
	MatchPath             []string          `json:"match_path"`
	Provider              *string           `json:"provider"`
	StartTime             *string           `json:"start_time"`
	PromptCost            string            `json:"prompt_cost"`
	CompletionCost        string            `json:"completion_cost"`
	PromptCostDetails     map[string]string `json:"prompt_cost_details"`
	CompletionCostDetails map[string]string `json:"completion_cost_details"`
	PromptTokensAbove     *int64            `json:"prompt_tokens_above"`
}

func (r *modelPriceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_model_price"
}

func (r *modelPriceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	defaultMatchPath := make([]attr.Value, len(modelPriceDefaultMatchPath))
	for i, key := range modelPriceDefaultMatchPath {
		defaultMatchPath[i] = types.StringValue(key)
	}
	costValidators := []validator.Number{modelPriceCostValidator{decimalColumn: true}}
	detailValidators := []validator.Map{
		mapvalidator.NoNullValues(),
		mapvalidator.ValueNumbersAre(modelPriceCostValidator{}),
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages a custom model price that LangSmith uses to calculate the cost of LLM runs, " +
			"for one workspace or every workspace in an organization. New prices apply to runs ingested afterwards; existing run costs aren't recalculated.\n\n" +
			"To add a long-context tier, give it the same `name`, `match_pattern`, `match_path`, `model_provider` and `start_time` as the model's standard price.\n\n" +
			"Workspace prices need the `model-price-map:read`, `create`, `update` and `delete` permissions. " +
			"Organization prices need `organization:model-price-map:read` and `organization:model-price-map:manage`. " +
			"Requires LangSmith 0.18 or later.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "ID of the model price.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"scope": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString(modelPriceScopeWorkspace),
				MarkdownDescription: "`workspace` (default) or `organization`. Organization prices apply to every workspace in the API key's organization. Changing this replaces the price.",
				Validators:          []validator.String{stringvalidator.OneOf(modelPriceScopeWorkspace, modelPriceScopeOrganization)},
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"workspace_id": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Workspace that owns the price. Defaults to the provider's workspace. Not allowed when `scope` is `organization`. Changing this replaces the price.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"organization_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "ID of the organization that owns the price. Only set when `scope` is `organization`.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Display name, usually the model name.",
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"match_pattern": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Regular expression in [Go syntax](https://pkg.go.dev/regexp/syntax) matched against the run's model name, for example `^gpt-4o$`.",
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1), modelPricePatternValidator{}},
			},
			"match_path": schema.ListAttribute{
				Optional:            true,
				Computed:            true,
				ElementType:         types.StringType,
				Default:             listdefault.StaticValue(types.ListValueMust(types.StringType, defaultMatchPath)),
				MarkdownDescription: fmt.Sprintf("Keys checked, in order, for the model name when the run has no `ls_model_name` metadata. Defaults to `[\"%s\"]`.", strings.Join(modelPriceDefaultMatchPath, "\", \"")),
			},
			"model_provider": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Only price runs from this provider (`ls_provider` metadata, case-insensitive), for example `openai`. Set it to override a default price for the same model, since prices with a provider take precedence over prices without one.",
				Validators:          []validator.String{modelPriceProviderValidator{}},
			},
			"start_time": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Only price runs that started at or after this RFC3339 timestamp, for example `2026-01-01T00:00:00Z`. When unset, the price applies to runs from any time.",
				Validators:          []validator.String{rfc3339MicrosecondValidator()},
			},
			"prompt_cost": schema.NumberAttribute{
				Required:            true,
				MarkdownDescription: "Cost in US dollars per input (prompt) token, with at most 12 decimal places. For example, $2.50 per million tokens is `0.0000025`.",
				Validators:          costValidators,
			},
			"completion_cost": schema.NumberAttribute{
				Required:            true,
				MarkdownDescription: "Cost in US dollars per output (completion) token, with at most 12 decimal places.",
				Validators:          costValidators,
			},
			"prompt_cost_details": schema.MapAttribute{
				Optional:            true,
				ElementType:         types.NumberType,
				MarkdownDescription: "Per-token input costs for specific token types, such as `cache_read`. Other input tokens use `prompt_cost`.",
				Validators:          detailValidators,
			},
			"completion_cost_details": schema.MapAttribute{
				Optional:            true,
				ElementType:         types.NumberType,
				MarkdownDescription: "Per-token output costs for specific token types, such as `reasoning`. Other output tokens use `completion_cost`.",
				Validators:          detailValidators,
			},
			"prompt_tokens_above": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: "Makes this a long-context tier: only requests with more input tokens than this use it. When unset, this is the model's standard price.",
				Validators:          []validator.Int64{int64validator.Between(0, 1<<53-1)},
			},
		},
	}
}

func (r *modelPriceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *modelPriceResource) ConfigValidators(context.Context) []resource.ConfigValidator {
	return []resource.ConfigValidator{modelPriceScopeValidator{}}
}

func (r *modelPriceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan modelPriceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	payload, diagnostics := modelPriceRequestFromModel(ctx, plan)
	resp.Diagnostics.Append(diagnostics...)
	if resp.Diagnostics.HasError() {
		return
	}
	var result modelPriceAPI
	if err := r.client.Post(ctx, modelPriceCollectionPath(plan.Scope.ValueString()), payload, &result, workspaceOpts(plan.WorkspaceID)...); err != nil {
		resp.Diagnostics.AddError("Unable to create model price", modelPriceWriteError(err))
		return
	}
	state, diagnostics := modelPriceModelFromAPI(ctx, result, plan)
	resp.Diagnostics.Append(diagnostics...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *modelPriceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state modelPriceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// After import the scope is unknown. The workspace route returns the
	// organization prices the workspace uses too, along with their scope.
	scope := state.Scope.ValueString()
	readPath := modelPriceItemPath(modelPriceScopeWorkspace, state.ID.ValueString())
	if scope != "" {
		readPath = modelPriceItemPath(scope, state.ID.ValueString())
	}
	var result modelPriceAPI
	if err := r.client.Get(ctx, readPath, nil, &result, workspaceOpts(state.WorkspaceID)...); err != nil {
		if isLangSmithNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read model price", err.Error())
		return
	}
	apiScope, err := modelPriceScopeFromAPI(result.Scope)
	if err != nil {
		resp.Diagnostics.AddError("Unsupported model price", err.Error())
		return
	}
	if scope == "" && apiScope == modelPriceScopeOrganization {
		// Organization prices belong to the API key's organization; the
		// workspace only served to find the price during import.
		state.WorkspaceID = types.StringNull()
	}
	state.Scope = types.StringValue(apiScope)
	next, diagnostics := modelPriceModelFromAPI(ctx, result, state)
	resp.Diagnostics.Append(diagnostics...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
}

func (r *modelPriceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan modelPriceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	payload, diagnostics := modelPriceRequestFromModel(ctx, plan)
	resp.Diagnostics.Append(diagnostics...)
	if resp.Diagnostics.HasError() {
		return
	}
	var result modelPriceAPI
	if err := r.client.Put(ctx, modelPriceItemPath(plan.Scope.ValueString(), plan.ID.ValueString()), payload, &result, workspaceOpts(plan.WorkspaceID)...); err != nil {
		resp.Diagnostics.AddError("Unable to update model price", modelPriceWriteError(err))
		return
	}
	state, diagnostics := modelPriceModelFromAPI(ctx, result, plan)
	resp.Diagnostics.Append(diagnostics...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *modelPriceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state modelPriceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.Delete(ctx, modelPriceItemPath(state.Scope.ValueString(), state.ID.ValueString()), nil, nil, workspaceOpts(state.WorkspaceID)...); err != nil && !isLangSmithNotFound(err) {
		resp.Diagnostics.AddError("Unable to delete model price", err.Error())
	}
}

func (r *modelPriceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	workspaceID, id, ok := splitWorkspaceImportID(req.ID)
	if !ok {
		resp.Diagnostics.AddError("Invalid Model Price Import ID", "Use price_id for the provider workspace, or workspace_id/price_id for an explicit workspace.")
		return
	}
	if workspaceID != "" {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), workspaceID)...)
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}

func modelPriceCollectionPath(scope string) string {
	if scope == modelPriceScopeOrganization {
		return modelPriceOrganizationPath
	}
	return modelPriceWorkspacePath
}

func modelPriceItemPath(scope, id string) string {
	return modelPriceCollectionPath(scope) + "/" + url.PathEscape(id)
}

func modelPriceScopeFromAPI(scope string) (string, error) {
	switch scope {
	case "WORKSPACE":
		return modelPriceScopeWorkspace, nil
	case "ORGANIZATION":
		return modelPriceScopeOrganization, nil
	case "BUILTIN":
		return "", errors.New("LangSmith default prices cannot be managed with Terraform; to price the model differently, create a langsmith_model_price with the same match_pattern")
	default:
		return "", fmt.Errorf("the server returned unknown model price scope %q", scope)
	}
}

func modelPriceWriteError(err error) string {
	var apiErr *langsmith.Error
	if errors.As(err, &apiErr) && apiErr.StatusCode == 409 {
		return "Another price in this scope already has the same match_pattern, match_path, model_provider, start_time and prompt_tokens_above. " +
			"Change one of them, or import the existing price with `terraform import`.\n\n" + err.Error()
	}
	return err.Error()
}

func modelPriceRequestFromModel(ctx context.Context, model modelPriceModel) (modelPriceRequest, diag.Diagnostics) {
	var diagnostics diag.Diagnostics
	payload := modelPriceRequest{
		Name:              model.Name.ValueString(),
		MatchPattern:      model.MatchPattern.ValueString(),
		Provider:          model.ModelProvider.ValueStringPointer(),
		StartTime:         model.StartTime.ValueStringPointer(),
		PromptCost:        modelPriceCostText(model.PromptCost.ValueBigFloat()),
		CompletionCost:    modelPriceCostText(model.CompletionCost.ValueBigFloat()),
		PromptTokensAbove: model.PromptTokensAbove.ValueInt64Pointer(),
	}
	diagnostics.Append(model.MatchPath.ElementsAs(ctx, &payload.MatchPath, false)...)
	var detailDiagnostics diag.Diagnostics
	payload.PromptCostDetails, detailDiagnostics = modelPriceCostDetails(ctx, model.PromptCostDetails)
	diagnostics.Append(detailDiagnostics...)
	payload.CompletionCostDetails, detailDiagnostics = modelPriceCostDetails(ctx, model.CompletionCostDetails)
	diagnostics.Append(detailDiagnostics...)
	return payload, diagnostics
}

func modelPriceCostDetails(ctx context.Context, value types.Map) (map[string]string, diag.Diagnostics) {
	if value.IsNull() || value.IsUnknown() {
		return nil, nil
	}
	var numbers map[string]*big.Float
	diagnostics := value.ElementsAs(ctx, &numbers, false)
	details := make(map[string]string, len(numbers))
	for key, number := range numbers {
		details[key] = modelPriceCostText(number)
	}
	return details, diagnostics
}

func modelPriceModelFromAPI(ctx context.Context, result modelPriceAPI, prior modelPriceModel) (modelPriceModel, diag.Diagnostics) {
	var diagnostics diag.Diagnostics
	next := prior
	next.ID = types.StringValue(result.ID)
	next.Name = types.StringValue(result.Name)
	next.MatchPattern = types.StringValue(result.MatchPattern)
	next.ModelProvider = types.StringPointerValue(result.Provider)
	next.PromptTokensAbove = types.Int64PointerValue(result.PromptTokensAbove)
	next.OrganizationID = types.StringPointerValue(result.OrganizationID)

	var listDiagnostics diag.Diagnostics
	next.MatchPath, listDiagnostics = types.ListValueFrom(ctx, types.StringType, result.MatchPath)
	diagnostics.Append(listDiagnostics...)

	next.StartTime = rfc3339StateValue(result.StartTime, prior.StartTime)

	var err error
	if next.PromptCost, err = modelPriceCostState(result.PromptCost, prior.PromptCost); err != nil {
		diagnostics.AddAttributeError(path.Root("prompt_cost"), "Invalid model price response", err.Error())
	}
	if next.CompletionCost, err = modelPriceCostState(result.CompletionCost, prior.CompletionCost); err != nil {
		diagnostics.AddAttributeError(path.Root("completion_cost"), "Invalid model price response", err.Error())
	}
	if next.PromptCostDetails, err = modelPriceCostDetailsState(ctx, result.PromptCostDetails, prior.PromptCostDetails); err != nil {
		diagnostics.AddAttributeError(path.Root("prompt_cost_details"), "Invalid model price response", err.Error())
	}
	if next.CompletionCostDetails, err = modelPriceCostDetailsState(ctx, result.CompletionCostDetails, prior.CompletionCostDetails); err != nil {
		diagnostics.AddAttributeError(path.Root("completion_cost_details"), "Invalid model price response", err.Error())
	}
	return next, diagnostics
}

// modelPriceCostText is the shortest decimal for the float64 nearest to number.
// The API returns every cost as a JSON float, so this is the value it stores,
// even when number comes from arithmetic such as 0.15 / 1000000.
func modelPriceCostText(number *big.Float) string {
	float, _ := number.Float64()
	return strconv.FormatFloat(float, 'g', -1, 64)
}

// modelPriceSameCost reports whether the API stores a and b as the same cost.
func modelPriceSameCost(a, b *big.Float) bool {
	x, _ := a.Float64()
	y, _ := b.Float64()
	return x == y
}

// modelPriceCostState keeps the prior cost when the API returned the same
// float64, so a cost written as arithmetic doesn't drift from its configuration.
func modelPriceCostState(apiValue json.Number, prior types.Number) (types.Number, error) {
	next, err := modelPriceNumber(apiValue)
	if err != nil || prior.IsNull() || prior.IsUnknown() || !modelPriceSameCost(prior.ValueBigFloat(), next.ValueBigFloat()) {
		return next, err
	}
	return prior, nil
}

func modelPriceCostDetailsState(ctx context.Context, apiValues map[string]json.Number, prior types.Map) (types.Map, error) {
	next, err := modelPriceNumberMap(apiValues)
	if err != nil || next.IsNull() || prior.IsNull() || prior.IsUnknown() {
		return next, err
	}
	var priorNumbers map[string]types.Number
	if diagnostics := prior.ElementsAs(ctx, &priorNumbers, false); diagnostics.HasError() {
		return next, nil
	}
	elements := next.Elements()
	for key, value := range elements {
		number, isNumber := value.(types.Number)
		if priorNumber, ok := priorNumbers[key]; ok && isNumber && !priorNumber.IsNull() && !priorNumber.IsUnknown() &&
			modelPriceSameCost(priorNumber.ValueBigFloat(), number.ValueBigFloat()) {
			elements[key] = priorNumber
		}
	}
	value, diagnostics := types.MapValue(types.NumberType, elements)
	if diagnostics.HasError() {
		return types.MapNull(types.NumberType), fmt.Errorf("build map: %v", diagnostics)
	}
	return value, nil
}

func modelPriceNumber(apiValue json.Number) (types.Number, error) {
	number, _, err := big.ParseFloat(apiValue.String(), 10, modelPriceNumberPrecision, big.ToNearestEven)
	if err != nil {
		return types.NumberNull(), fmt.Errorf("the server returned %q, which is not a decimal number: %w", apiValue, err)
	}
	return types.NumberValue(number), nil
}

func modelPriceNumberMap(apiValues map[string]json.Number) (types.Map, error) {
	if apiValues == nil {
		return types.MapNull(types.NumberType), nil
	}
	elements := make(map[string]attr.Value, len(apiValues))
	for key, apiValue := range apiValues {
		number, err := modelPriceNumber(apiValue)
		if err != nil {
			return types.MapNull(types.NumberType), fmt.Errorf("%s: %w", key, err)
		}
		elements[key] = number
	}
	value, diagnostics := types.MapValue(types.NumberType, elements)
	if diagnostics.HasError() {
		return types.MapNull(types.NumberType), fmt.Errorf("build map: %v", diagnostics)
	}
	return value, nil
}

// modelPriceCostValidator rejects costs the API would round to a different
// float64, which Terraform would report as drift. Every cost comes back as a
// JSON float; prompt_cost and completion_cost are also stored as DECIMAL(18, 12).
type modelPriceCostValidator struct{ decimalColumn bool }

func (v modelPriceCostValidator) Description(context.Context) string {
	if v.decimalColumn {
		return fmt.Sprintf("must have at most %d decimal places and be under 1,000,000", modelPriceCostScale)
	}
	return "must fit in a 64-bit float"
}

func (v modelPriceCostValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v modelPriceCostValidator) ValidateNumber(ctx context.Context, req validator.NumberRequest, resp *validator.NumberResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	number := req.ConfigValue.ValueBigFloat()
	text := modelPriceCostText(number)
	exact, ok := new(big.Rat).SetString(text)
	if !ok {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid cost", fmt.Sprintf("%s %s.", number.Text('g', -1), v.Description(ctx)))
		return
	}
	valid := exact.Sign() == number.Sign()
	if v.decimalColumn {
		scaled := new(big.Rat).Mul(exact, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(modelPriceCostScale), nil)))
		limit := new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(modelPriceCostIntegerDigits), nil))
		valid = valid && scaled.IsInt() && new(big.Rat).Abs(exact).Cmp(limit) < 0
	}
	if !valid {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid cost", fmt.Sprintf("%s %s.", text, v.Description(ctx)))
	}
}

// modelPriceProviderValidator rejects values the API would change by
// trimming whitespace with Python's str.strip.
type modelPriceProviderValidator struct{}

func (modelPriceProviderValidator) Description(context.Context) string {
	return "must not be empty or start or end with whitespace"
}

func (v modelPriceProviderValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v modelPriceProviderValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	value := req.ConfigValue.ValueString()
	if value == "" || strings.TrimFunc(value, modelPricePythonSpace) != value {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid model_provider", fmt.Sprintf("%q %s.", value, v.Description(ctx)))
	}
}

// modelPricePythonSpace matches the characters Python's str.strip removes,
// which also include the ASCII information separators.
func modelPricePythonSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// modelPricePatternValidator rejects patterns LangSmith's Go pricing cannot
// compile: one stops cost calculation for every run that reaches it.
type modelPricePatternValidator struct{}

func (modelPricePatternValidator) Description(context.Context) string {
	return "must be a regular expression in Go syntax"
}

func (v modelPricePatternValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v modelPricePatternValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if _, err := regexp.Compile(req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid match_pattern", fmt.Sprintf("LangSmith matches model names with Go regular expressions: %s.", err))
	}
}

// modelPriceScopeValidator rejects workspace_id on organization prices, which
// always belong to the organization of the provider's API key.
type modelPriceScopeValidator struct{}

func (modelPriceScopeValidator) Description(context.Context) string {
	return "workspace_id cannot be set when scope is organization"
}

func (v modelPriceScopeValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v modelPriceScopeValidator) ValidateResource(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var scope, workspaceID types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("scope"), &scope)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("workspace_id"), &workspaceID)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if scope.IsUnknown() || workspaceID.IsUnknown() {
		return
	}
	if scope.ValueString() == modelPriceScopeOrganization && !workspaceID.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("workspace_id"), "Invalid workspace_id", "workspace_id cannot be set when scope is organization.")
	}
}
