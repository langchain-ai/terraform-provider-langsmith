package provider

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// useStateForUnknownDescription is the canonical description emitted by
// {int64,string}planmodifier.UseStateForUnknown(). We match on it to assert the
// right plan modifier is wired up without depending on framework internals.
const useStateForUnknownDescription = "Once set, the value of this attribute in state will not change."

func TestRunRuleImplementsModifyPlanAndExtractsURLEnvReferences(t *testing.T) {
	if _, ok := NewRunRuleResource().(resource.ResourceWithModifyPlan); !ok {
		t.Fatal("NewRunRuleResource does not implement resource.ResourceWithModifyPlan")
	}

	objectType := types.ObjectType{AttrTypes: map[string]attr.Type{
		"url":          types.StringType,
		"url_env":      types.StringType,
		"headers_json": types.StringType,
	}}
	webhooks := types.ListValueMust(objectType, []attr.Value{
		types.ObjectValueMust(objectType.AttrTypes, map[string]attr.Value{
			"url":          types.StringNull(),
			"url_env":      types.StringValue("RUN_RULE_WEBHOOK_URL"),
			"headers_json": types.StringNull(),
		}),
		types.ObjectUnknown(objectType.AttrTypes),
	})

	refs, err := urlEnvReferencesFromNestedList(webhooks)
	if err != nil {
		t.Fatalf("urlEnvReferencesFromNestedList returned error: %v", err)
	}
	if len(refs) != 2 || refs[0].ValueString() != "RUN_RULE_WEBHOOK_URL" || !refs[1].IsUnknown() {
		t.Fatalf("refs = %#v, want RUN_RULE_WEBHOOK_URL followed by unknown", refs)
	}
}

// TestRunRuleEvaluatorVersionUsesStateForUnknown is a regression test for the
// run-rule apply failure:
//
//	Error: Unable to Update LangSmith Run Rule
//	PATCH .../api/v1/runs/rules/<id>: 400 Bad Request
//	{"detail":"Evaluator reuse is not supported for evaluator versions < 3."}
//
// evaluator_version is Optional+Computed. Without a plan modifier, any in-place
// update replans it as unknown ("known after apply"), the provider converts the
// unknown to nil (intPtr) and drops it from the PATCH body (omitempty). The
// backend then sees evaluator_version=null, computes at_least_v3 = (None or 0) >= 3
// = false, routes to the legacy update path, and rejects the evaluator_id reuse.
//
// UseStateForUnknown carries the prior version (e.g. 3) into the plan so it is
// sent in the PATCH, routing the backend to update_rule_v3 where reuse is allowed.
func TestRunRuleEvaluatorVersionUsesStateForUnknown(t *testing.T) {
	ctx := context.Background()

	var resp resource.SchemaResponse
	(&RunRuleResource{}).Schema(ctx, resource.SchemaRequest{}, &resp)

	raw, ok := resp.Schema.Attributes["evaluator_version"]
	if !ok {
		t.Fatal("evaluator_version attribute missing from run rule schema")
	}
	attr, ok := raw.(schema.Int64Attribute)
	if !ok {
		t.Fatalf("evaluator_version is %T, want schema.Int64Attribute", raw)
	}
	if !attr.Optional || !attr.Computed {
		t.Fatalf("evaluator_version Optional=%v Computed=%v, want both true (precondition for UseStateForUnknown)", attr.Optional, attr.Computed)
	}

	mods := attr.Int64PlanModifiers()
	for _, m := range mods {
		if m.Description(ctx) == useStateForUnknownDescription {
			return // found it
		}
	}
	t.Fatalf("evaluator_version is missing a UseStateForUnknown plan modifier (have %d modifiers); without it, in-place updates replan it as unknown and the provider drops it from the PATCH, breaking evaluator reuse", len(mods))
}

// TestRunRuleInlineEvaluatorsFollowPriorState is a regression test for a permanent
// diff on rules that attach a saved evaluator via evaluator_id.
//
// smith-backend always returns an evaluator_id (it auto-creates a backing evaluator
// even for inline rules) and echoes the evaluator back inline under code_evaluators /
// evaluators. Importing that echo into code_evaluators_json / evaluators_json when the
// config left them null produced a permanent diff:
//
//	~ resource "langsmith_run_rule" "commands" {
//	  - code_evaluators_json = jsonencode([...]) -> null
//	  }
//
// Because the response is identical for saved-evaluator and inline rules, the returned
// evaluator_id can't be the signal. modelFromRunRuleAPI must key off the prior
// config/state: keep the inline attributes null when they were null (saved-evaluator
// rule), and surface the backend's copy only when the user configured inline.
func TestRunRuleInlineEvaluatorsFollowPriorState(t *testing.T) {
	code := []json.RawMessage{json.RawMessage(`{"code":"function performEval(){}","language":"javascript"}`)}
	evID := "eval-1"

	// Saved-evaluator rule: prior inline state is null and the backend returns both an
	// evaluator_id and the resolved code inline. The inline attributes must stay null.
	saved := runRuleAPI{ID: "rule-1", EvaluatorID: &evID, CodeEvaluators: code}
	next, diags := modelFromRunRuleAPI(saved, runRuleModel{})
	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if !next.CodeEvaluatorsJSON.IsNull() {
		t.Errorf("code_evaluators_json = %q, want null when the prior value was null", next.CodeEvaluatorsJSON.ValueString())
	}
	if !next.EvaluatorsJSON.IsNull() {
		t.Errorf("evaluators_json = %q, want null when the prior value was null", next.EvaluatorsJSON.ValueString())
	}

	// Inline rule: the user configured code_evaluators_json (prior non-null) and the
	// backend also reports a generated evaluator_id. The inline list must still be
	// surfaced — despite the evaluator_id — so the configured value round-trips.
	prior := runRuleModel{CodeEvaluatorsJSON: types.StringValue(`[{"code":"x","language":"javascript"}]`)}
	inline := runRuleAPI{ID: "rule-2", EvaluatorID: &evID, CodeEvaluators: code}
	next, diags = modelFromRunRuleAPI(inline, prior)
	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if next.CodeEvaluatorsJSON.IsNull() {
		t.Error("code_evaluators_json is null, want the inline list surfaced when the prior value was set")
	}
}

// TestRunRuleRejectsEvaluatorIDWithInline asserts the provider rejects a rule that
// combines evaluator_id with inline evaluator definitions, matching smith-backend's
// 422 (rules.py: "Provide either evaluator_id or evaluators/code_evaluators, not both").
func TestRunRuleRejectsEvaluatorIDWithInline(t *testing.T) {
	plan := runRuleModel{
		SessionID:          types.StringValue("11111111-1111-1111-1111-111111111111"),
		SamplingRate:       types.Float64Value(1),
		EvaluatorID:        types.StringValue("eval-1"),
		CodeEvaluatorsJSON: types.StringValue(`[{"code":"x","language":"javascript"}]`),
	}
	if d := validateRunRulePlan(plan); d == nil || !d.HasError() {
		t.Fatal("expected validateRunRulePlan to reject evaluator_id combined with inline code_evaluators_json")
	}
}

// TestRunRuleEvaluatorIDFollowsPriorState is a regression test for the inconsistent-result
// error on inline-evaluator rules. smith-backend assigns a generated evaluator_id even when
// the config leaves it unset; evaluator_id is Optional (not Computed), so writing that
// generated id into state when the user didn't configure one fails apply with
// "provider produced inconsistent result after apply" (planned null, got a string).
// modelFromRunRuleAPI must keep evaluator_id null unless the user actually set it.
func TestRunRuleEvaluatorIDFollowsPriorState(t *testing.T) {
	genID := "generated-by-backend"

	// Inline rule: user left evaluator_id unset (prior null); backend returns a generated
	// id. It must NOT be imported into state.
	inline := runRuleAPI{ID: "rule-1", EvaluatorID: &genID}
	next, diags := modelFromRunRuleAPI(inline, runRuleModel{})
	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if !next.EvaluatorID.IsNull() {
		t.Errorf("evaluator_id = %q, want null when the user did not configure evaluator_id", next.EvaluatorID.ValueString())
	}

	// Saved-evaluator rule: user set evaluator_id (prior non-null); the API value is reflected.
	savedID := "eval-1"
	prior := runRuleModel{EvaluatorID: types.StringValue(savedID)}
	saved := runRuleAPI{ID: "rule-2", EvaluatorID: &savedID}
	next, diags = modelFromRunRuleAPI(saved, prior)
	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if next.EvaluatorID.ValueString() != savedID {
		t.Errorf("evaluator_id = %q, want %q reflected when the user configured it", next.EvaluatorID.ValueString(), savedID)
	}
}

func trajectoryRulePlan() runRuleModel {
	return runRuleModel{
		SessionID:    types.StringValue("11111111-1111-1111-1111-111111111111"),
		SamplingRate: types.Float64Value(1),
		EvaluatorID:  types.StringValue("eval-1"),
		GroupBy:      types.StringValue("trajectory_id"),
	}
}

func TestRunRuleGroupByValues(t *testing.T) {
	for value, wantError := range map[string]bool{"thread_id": false, "trajectory_id": false, "trace_id": true} {
		plan := trajectoryRulePlan()
		plan.GroupBy = types.StringValue(value)
		if d := validateRunRulePlan(plan); d.HasError() != wantError {
			t.Errorf("group_by %q: diagnostics = %v, want error %v", value, d, wantError)
		}
	}
}

func TestRunRuleTrajectoryRejectsUnsupportedFields(t *testing.T) {
	for name, edit := range map[string]func(*runRuleModel){
		"dataset source": func(p *runRuleModel) {
			p.SessionID = types.StringNull()
			p.DatasetID = types.StringValue("22222222-2222-2222-2222-222222222222")
		},
		"annotation queue": func(p *runRuleModel) { p.AddToAnnotationQueueID = types.StringValue("q") },
		"dataset":          func(p *runRuleModel) { p.AddToDatasetID = types.StringValue("d") },
		"webhooks":         func(p *runRuleModel) { p.Webhooks = []runRuleWebhook{{URL: types.StringValue("https://example.com")}} },
		"extend only":      func(p *runRuleModel) { p.ExtendOnly = types.BoolValue(true) },
		"extended stats":   func(p *runRuleModel) { p.IncludeExtendedStats = types.BoolValue(true) },
		"few shot":         func(p *runRuleModel) { p.NumFewShotExamples = types.Int64Value(3) },
		"alignment queue":  func(p *runRuleModel) { p.CreateAlignmentQueue = types.BoolValue(true) },
		"inline code": func(p *runRuleModel) {
			p.EvaluatorID = types.StringNull()
			p.CodeEvaluatorsJSON = types.StringValue(`[{"code":"x"}]`)
		},
	} {
		plan := trajectoryRulePlan()
		edit(&plan)
		if d := validateRunRulePlan(plan); !d.HasError() {
			t.Errorf("%s: expected an error on a trajectory rule", name)
		}
	}
	if d := validateRunRulePlan(trajectoryRulePlan()); d.HasError() {
		t.Fatalf("plain trajectory rule: %v", d)
	}
}

func TestRunRuleGroupByKindChangeRequiresReplace(t *testing.T) {
	var schemaResp resource.SchemaResponse
	NewRunRuleResource().Schema(context.Background(), resource.SchemaRequest{}, &schemaResp)
	// Any non-null prior state marks an existing rule; the modifier reads only
	// StateValue and PlanValue.
	existing := tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(schemaResp.Schema.Type().TerraformType(context.Background()), tftypes.UnknownValue)}
	str := func(v string) types.String {
		if v == "" {
			return types.StringNull()
		}
		return types.StringValue(v)
	}
	for _, tc := range []struct {
		before, after string
		want          bool
	}{
		{"thread_id", "trajectory_id", true},
		{"trajectory_id", "thread_id", true},
		{"trajectory_id", "", true},
		{"", "trajectory_id", true},
		{"thread_id", "", false},
		{"", "thread_id", false},
		{"trajectory_id", "trajectory_id", false},
	} {
		req := planmodifier.StringRequest{State: existing, StateValue: str(tc.before), PlanValue: str(tc.after)}
		var resp stringplanmodifier.RequiresReplaceIfFuncResponse
		groupByKindChanges(context.Background(), req, &resp)
		if resp.RequiresReplace != tc.want {
			t.Errorf("%q -> %q: RequiresReplace = %v, want %v", tc.before, tc.after, resp.RequiresReplace, tc.want)
		}
	}
	// Create has no prior state and never replaces.
	var resp stringplanmodifier.RequiresReplaceIfFuncResponse
	groupByKindChanges(context.Background(), planmodifier.StringRequest{StateValue: types.StringNull(), PlanValue: types.StringValue("trajectory_id")}, &resp)
	if resp.RequiresReplace {
		t.Error("create: RequiresReplace = true, want false")
	}
}

// A switch to trajectory_id replaces the rule, and Terraform deletes the old
// rule first, so an invalid trajectory target must fail at plan time.
func TestRunRulePlanRejectsInvalidTrajectoryTarget(t *testing.T) {
	r := mustAs[*RunRuleResource](t, NewRunRuleResource())
	for name, tc := range map[string]struct {
		edit      func(*runRuleModel)
		wantError bool
	}{
		"plain trajectory rule":     {edit: func(*runRuleModel) {}},
		"annotation queue kept":     {edit: func(p *runRuleModel) { p.AddToAnnotationQueueID = types.StringValue("q") }, wantError: true},
		"queue unknown until apply": {edit: func(p *runRuleModel) { p.AddToAnnotationQueueID = types.StringUnknown() }},
		"thread rule with a queue is fine": {edit: func(p *runRuleModel) {
			p.GroupBy = types.StringValue("thread_id")
			p.AddToAnnotationQueueID = types.StringValue("q")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			model := trajectoryRulePlan()
			tc.edit(&model)
			state := managedToolTestState(t, r, &model)
			diags := trajectoryPlanDiagnostics(context.Background(), tfsdk.Plan(state))
			if diags.HasError() != tc.wantError {
				t.Fatalf("diagnostics = %v, want error %v", diags, tc.wantError)
			}
		})
	}
}
