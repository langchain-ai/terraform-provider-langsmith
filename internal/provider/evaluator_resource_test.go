package provider

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func codeEvaluatorPlan(code codeEvaluatorModel) evaluatorModel {
	return evaluatorModel{
		Name:          types.StringValue("detector"),
		Type:          types.StringValue(evaluatorTypeCode),
		CodeEvaluator: &code,
	}
}

func basicCodeModel() codeEvaluatorModel {
	return codeEvaluatorModel{
		Code:                    types.StringValue("def evaluate(ctx): ..."),
		Language:                types.StringNull(),
		AdvancedFeaturesEnabled: types.BoolNull(),
		Dependencies:            types.StringNull(),
		CodeEvaluatorInput:      types.StringNull(),
		WorkspaceSecretsKeys:    types.SetNull(types.StringType),
	}
}

func sandboxCodeModel() codeEvaluatorModel {
	code := basicCodeModel()
	code.AdvancedFeaturesEnabled = types.BoolValue(true)
	code.Dependencies = types.StringValue("httpx==0.28.1\n")
	code.CodeEvaluatorInput = types.StringValue("trajectory")
	code.WorkspaceSecretsKeys = types.SetValueMust(types.StringType, []attr.Value{types.StringValue("JUDGE_API_KEY")})
	return code
}

func marshalCode(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	code, _ := out["code_evaluator"].(map[string]any)
	return code
}

// Workspaces without sandbox evaluators reject the advanced fields even as
// false or null, so a plain code evaluator must not send them.
func TestCreateCodeEvaluatorOmitsUnsetAdvancedFields(t *testing.T) {
	payload, err := createEvaluatorPayloadFromModel(context.Background(), codeEvaluatorPlan(basicCodeModel()))
	if err != nil {
		t.Fatal(err)
	}
	code := marshalCode(t, payload)
	for _, key := range []string{"advanced_features_enabled", "dependencies", "code_evaluator_input", "workspace_secrets_keys"} {
		if _, ok := code[key]; ok {
			t.Errorf("create payload has %q, want it omitted: %v", key, code)
		}
	}
}

func TestCreateCodeEvaluatorSendsAdvancedFields(t *testing.T) {
	payload, err := createEvaluatorPayloadFromModel(context.Background(), codeEvaluatorPlan(sandboxCodeModel()))
	if err != nil {
		t.Fatal(err)
	}
	code := marshalCode(t, payload)
	if code["advanced_features_enabled"] != true ||
		code["dependencies"] != "httpx==0.28.1\n" ||
		code["code_evaluator_input"] != "trajectory" {
		t.Fatalf("create payload = %v", code)
	}
	keys, _ := code["workspace_secrets_keys"].([]any)
	if len(keys) != 1 || keys[0] != "JUDGE_API_KEY" {
		t.Fatalf("workspace_secrets_keys = %v", code["workspace_secrets_keys"])
	}
}

func TestCodeEvaluatorAdvancedFieldsRequireAdvancedFeatures(t *testing.T) {
	code := sandboxCodeModel()
	code.AdvancedFeaturesEnabled = types.BoolNull()
	_, err := createEvaluatorPayloadFromModel(context.Background(), codeEvaluatorPlan(code))
	if err == nil || !strings.Contains(err.Error(), "advanced_features_enabled = true") {
		t.Fatalf("err = %v, want advanced_features_enabled error", err)
	}
}

func TestUpdateCodeEvaluatorClearsRemovedFields(t *testing.T) {
	previous := codeEvaluatorPlan(sandboxCodeModel())
	payload, err := updateEvaluatorPayloadFromModel(context.Background(), codeEvaluatorPlan(basicCodeModel()), previous)
	if err != nil {
		t.Fatal(err)
	}
	code := marshalCode(t, payload)
	if v, ok := code["advanced_features_enabled"]; !ok || v != false {
		t.Errorf("advanced_features_enabled = %v (present %v), want false", v, ok)
	}
	for _, key := range []string{"dependencies", "code_evaluator_input"} {
		if v, ok := code[key]; !ok || v != nil {
			t.Errorf("%s = %v (present %v), want explicit null", key, v, ok)
		}
	}
	if keys, ok := code["workspace_secrets_keys"].([]any); !ok || len(keys) != 0 {
		t.Errorf("workspace_secrets_keys = %v, want []", code["workspace_secrets_keys"])
	}
}

func TestUpdateCodeEvaluatorOmitsNeverSetFields(t *testing.T) {
	previous := codeEvaluatorPlan(basicCodeModel())
	payload, err := updateEvaluatorPayloadFromModel(context.Background(), codeEvaluatorPlan(basicCodeModel()), previous)
	if err != nil {
		t.Fatal(err)
	}
	code := marshalCode(t, payload)
	for _, key := range []string{"advanced_features_enabled", "dependencies", "code_evaluator_input", "workspace_secrets_keys"} {
		if _, ok := code[key]; ok {
			t.Errorf("update payload has %q, want it omitted: %v", key, code)
		}
	}
}

// The API reports false, "" and [] for unset fields; with nothing in config,
// state must stay null so plans show no diff.
func TestCodeEvaluatorReadKeepsUnsetFieldsNull(t *testing.T) {
	falseValue, empty := false, ""
	api := codeEvaluatorAPI{Code: "x", Language: "python", AdvancedFeaturesEnabled: &falseValue, Dependencies: &empty, WorkspaceSecretsKeys: []string{}}
	previous := basicCodeModel()
	got, diags := codeEvaluatorModelFromAPI(context.Background(), api, &previous)
	if diags.HasError() {
		t.Fatal(diags)
	}
	if !got.AdvancedFeaturesEnabled.IsNull() || !got.Dependencies.IsNull() || !got.CodeEvaluatorInput.IsNull() || !got.WorkspaceSecretsKeys.IsNull() {
		t.Fatalf("got %+v, want advanced fields null", got)
	}
}

func TestCodeEvaluatorReadPopulatesSetFieldsOnImport(t *testing.T) {
	trueValue, deps, input := true, "httpx\n", "thread"
	api := codeEvaluatorAPI{Code: "x", Language: "python", AdvancedFeaturesEnabled: &trueValue, Dependencies: &deps, CodeEvaluatorInput: &input, WorkspaceSecretsKeys: []string{"A", "B"}}
	got, diags := codeEvaluatorModelFromAPI(context.Background(), api, nil)
	if diags.HasError() {
		t.Fatal(diags)
	}
	if !got.AdvancedFeaturesEnabled.ValueBool() || got.Dependencies.ValueString() != deps || got.CodeEvaluatorInput.ValueString() != input || len(got.WorkspaceSecretsKeys.Elements()) != 2 {
		t.Fatalf("got %+v", got)
	}
}

func TestEvaluatorModifyPlanAdvancedFields(t *testing.T) {
	for _, tc := range []struct {
		name      string
		edit      func(*codeEvaluatorModel)
		wantError bool
	}{
		{name: "plain code evaluator", edit: func(*codeEvaluatorModel) {}},
		{name: "sandbox evaluator", edit: func(c *codeEvaluatorModel) { *c = sandboxCodeModel() }},
		// ignore_changes on the flag carries true from state into the plan
		// while the config omits it.
		{name: "flag kept from state, dependencies added", edit: func(c *codeEvaluatorModel) {
			c.AdvancedFeaturesEnabled = types.BoolValue(true)
			c.Dependencies = types.StringValue("httpx==0.28.1\n")
		}},
		{name: "input without advanced", wantError: true, edit: func(c *codeEvaluatorModel) {
			c.CodeEvaluatorInput = types.StringValue("thread")
		}},
		{name: "dependencies with advanced false", wantError: true, edit: func(c *codeEvaluatorModel) {
			c.AdvancedFeaturesEnabled = types.BoolValue(false)
			c.Dependencies = types.StringValue("httpx\n")
		}},
		{name: "secrets without advanced", wantError: true, edit: func(c *codeEvaluatorModel) {
			c.WorkspaceSecretsKeys = types.SetValueMust(types.StringType, []attr.Value{types.StringValue("K")})
		}},
		{name: "advanced unknown until apply", edit: func(c *codeEvaluatorModel) {
			*c = sandboxCodeModel()
			c.AdvancedFeaturesEnabled = types.BoolUnknown()
		}},
		{name: "input unknown until apply", edit: func(c *codeEvaluatorModel) {
			c.CodeEvaluatorInput = types.StringUnknown()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &EvaluatorResource{}
			code := basicCodeModel()
			tc.edit(&code)
			model := codeEvaluatorPlan(code)
			model.ID, model.WorkspaceID, model.CreatedAt, model.UpdatedAt = types.StringNull(), types.StringNull(), types.StringNull(), types.StringNull()
			model.FeedbackKeys = types.ListNull(types.StringType)
			model.DeleteRunRulesOnDestroy = types.BoolNull()
			state := managedToolTestState(t, r, &model)
			response := resource.ModifyPlanResponse{Plan: tfsdk.Plan(state)}
			r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{Plan: tfsdk.Plan(state)}, &response)
			if response.Diagnostics.HasError() != tc.wantError {
				t.Fatalf("diagnostics = %v", response.Diagnostics)
			}
		})
	}
}

// An existing evaluator only warns, because Terraform plans a replacement
// against the old state first and an error there would stop it.
func TestEvaluatorModifyPlanWarnsForExistingEvaluator(t *testing.T) {
	r := &EvaluatorResource{}
	code := basicCodeModel()
	code.Dependencies = types.StringValue("httpx\n")
	model := codeEvaluatorPlan(code)
	model.ID, model.WorkspaceID, model.CreatedAt, model.UpdatedAt = types.StringValue("eval-id"), types.StringNull(), types.StringNull(), types.StringNull()
	model.FeedbackKeys = types.ListNull(types.StringType)
	model.DeleteRunRulesOnDestroy = types.BoolNull()
	plan := managedToolTestState(t, r, &model)
	response := resource.ModifyPlanResponse{Plan: tfsdk.Plan(plan)}
	r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{Plan: tfsdk.Plan(plan), State: plan}, &response)
	if response.Diagnostics.HasError() || response.Diagnostics.WarningsCount() != 1 {
		t.Fatalf("diagnostics = %v, want one warning", response.Diagnostics)
	}
}

func TestEvaluatorModifyPlanWithoutCodeEvaluator(t *testing.T) {
	r := &EvaluatorResource{}
	model := evaluatorModel{
		ID: types.StringNull(), WorkspaceID: types.StringNull(), Name: types.StringValue("judge"),
		Type: types.StringValue(evaluatorTypeLLM), FeedbackKeys: types.ListNull(types.StringType),
		DeleteRunRulesOnDestroy: types.BoolNull(), CreatedAt: types.StringNull(), UpdatedAt: types.StringNull(),
	}
	state := managedToolTestState(t, r, &model)
	response := resource.ModifyPlanResponse{Plan: tfsdk.Plan(state)}
	r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{Plan: tfsdk.Plan(state)}, &response)
	if response.Diagnostics.HasError() {
		t.Fatalf("diagnostics = %v", response.Diagnostics)
	}
}

func TestEvaluatorModifyPlanSkipsDestroy(t *testing.T) {
	r := &EvaluatorResource{}
	var schemaResp resource.SchemaResponse
	r.Schema(context.Background(), resource.SchemaRequest{}, &schemaResp)
	plan := tfsdk.Plan{Schema: schemaResp.Schema, Raw: tftypes.NewValue(schemaResp.Schema.Type().TerraformType(context.Background()), nil)}
	var response resource.ModifyPlanResponse
	r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{Plan: plan}, &response)
	if response.Diagnostics.HasError() {
		t.Fatalf("diagnostics = %v", response.Diagnostics)
	}
}

func TestWorkspaceSecretsKeysRejectsPaddedNames(t *testing.T) {
	var schemaResp resource.SchemaResponse
	(&EvaluatorResource{}).Schema(context.Background(), resource.SchemaRequest{}, &schemaResp)
	codeBlock := mustAs[schema.SingleNestedAttribute](t, schemaResp.Schema.Attributes["code_evaluator"])
	validators := mustAs[schema.SetAttribute](t, codeBlock.Attributes["workspace_secrets_keys"]).Validators
	for name, wantError := range map[string]bool{"JUDGE_API_KEY": false, "JUDGE_API_KEY ": true, " K": true, "": true, "A B": false} {
		value := types.SetValueMust(types.StringType, []attr.Value{types.StringValue(name)})
		var response validator.SetResponse
		for _, v := range validators {
			v.ValidateSet(context.Background(), validator.SetRequest{ConfigValue: value}, &response)
		}
		if response.Diagnostics.HasError() != wantError {
			t.Errorf("%q: diagnostics = %v, want error %v", name, response.Diagnostics, wantError)
		}
	}
}
