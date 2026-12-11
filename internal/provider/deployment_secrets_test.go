package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestDeploymentSecretsPlan(t *testing.T) {
	ctx := context.Background()
	r := &DeploymentResource{}
	var schema resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schema)
	for _, tc := range []struct {
		name    string
		secrets types.Map
		changed bool
		unknown bool
	}{
		{"changed", types.MapValueMust(types.StringType, map[string]attr.Value{"KEY": types.StringValue("new")}), true, false},
		{"omitted", types.MapNull(types.StringType), false, false},
		{"unknown map", types.MapUnknown(types.StringType), true, true},
		{"unknown value", types.MapValueMust(types.StringType, map[string]attr.Value{"KEY": types.StringUnknown()}), true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := testDeploymentModel()
			model.SourceConfig.ResourceSpec = nil
			model.Secrets = types.MapNull(types.StringType)
			model.SecretsVersion = types.StringNull()
			model.LatestRevisionID = types.StringValue(testRevisionID)
			state := tfsdk.State{Schema: schema.Schema}
			if diags := state.Set(ctx, model); diags.HasError() {
				t.Fatal(diags)
			}
			if diags := state.SetAttribute(ctx, path.Root("secrets_hash"), "old-hash"); diags.HasError() {
				t.Fatal(diags)
			}
			config := tfsdk.State{Schema: schema.Schema}
			model.Secrets = tc.secrets
			if diags := config.Set(ctx, model); diags.HasError() {
				t.Fatal(diags)
			}
			plan := tfsdk.Plan{Schema: schema.Schema, Raw: state.Raw}
			response := resource.ModifyPlanResponse{Plan: plan}
			r.ModifyPlan(ctx, resource.ModifyPlanRequest{
				State: state, Plan: plan,
				Config: tfsdk.Config{Schema: schema.Schema, Raw: config.Raw},
			}, &response)
			if response.Diagnostics.HasError() {
				t.Fatal(response.Diagnostics)
			}
			var hash, revision types.String
			if diags := response.Plan.GetAttribute(ctx, path.Root("secrets_hash"), &hash); diags.HasError() {
				t.Fatal(diags)
			}
			if diags := response.Plan.GetAttribute(ctx, path.Root("latest_revision_id"), &revision); diags.HasError() {
				t.Fatal(diags)
			}
			if hash.IsUnknown() != tc.unknown || (hash.ValueString() != "old-hash") != tc.changed {
				t.Fatal("planned digest did not reflect configured environment")
			}
			if revision.IsUnknown() != tc.changed {
				t.Fatal("revision metadata must become unknown when the environment changes")
			}
		})
	}
}

func TestDeploymentSecretsHash(t *testing.T) {
	values := types.MapValueMust(types.StringType, map[string]attr.Value{
		"Z": types.StringValue("line one\nline two\n"), "A": types.StringValue(""),
	})
	hash, err := deploymentSecretsHash(values)
	if err != nil || hash.IsUnknown() || len(hash.ValueString()) != 64 {
		t.Fatal("known environment did not produce a SHA-256 digest")
	}
	first, second := "", "line one\nline two\n"
	remote, err := deploymentAPISecretsHash([]deploymentSecretAPI{{Name: "A", Value: &first}, {Name: "Z", Value: &second}})
	if err != nil || !remote.Equal(hash) {
		t.Fatal("API ordering or empty strings changed the digest")
	}
	for _, values := range []map[string]string{
		{"Z": "line one\nline two", "A": ""},
		{"Z": "line one\nline two\n"},
		{"Z": "line one\nline two\n", "B": ""},
	} {
		if deploymentEnvironmentHash(values).Equal(hash) {
			t.Fatal("value, key deletion, or key rename failed to change the digest")
		}
	}
	if deploymentEnvironmentHash(map[string]string{"a": "bc"}).Equal(deploymentEnvironmentHash(map[string]string{"ab": "c"})) {
		t.Fatal("hash did not preserve key/value boundaries")
	}
	if _, err := deploymentSecretsHash(types.MapValueMust(types.StringType, map[string]attr.Value{"A": types.StringNull()})); err == nil {
		t.Fatal("null environment value was accepted")
	}
	if _, err := deploymentAPISecretsHash([]deploymentSecretAPI{{Name: "A"}}); err == nil {
		t.Fatal("redacted API value was accepted")
	}
	if _, err := deploymentAPISecretsHash([]deploymentSecretAPI{{Name: "A", Value: &first}, {Name: "A", Value: &second}}); err == nil {
		t.Fatal("duplicate API names were accepted")
	}
}

func TestDeploymentSecretsRejectChangesAfterPlanning(t *testing.T) {
	plan := testDeploymentModel()
	plan.SecretsHash = deploymentEnvironmentHash(map[string]string{"KEY": "planned"})
	config := plan
	config.Secrets = types.MapValueMust(types.StringType, map[string]attr.Value{"KEY": types.StringValue("changed-after-plan")})
	if err := setDeploymentSecrets(&plan, config); err == nil {
		t.Fatal("changed ephemeral values were accepted against a saved plan")
	}
	plan.SecretsHash = types.StringUnknown()
	if err := setDeploymentSecrets(&plan, config); err != nil || plan.SecretsHash.IsUnknown() {
		t.Fatal("values unknown during planning did not resolve at apply")
	}
}

func TestSecretsPayloadTypesEachValueByItsAttribute(t *testing.T) {
	public := types.MapValueMust(types.StringType, map[string]attr.Value{
		"LOG_LEVEL": types.StringValue("info"),
		"SHARED":    types.StringValue("public"),
	})
	secret := types.MapValueMust(types.StringType, map[string]attr.Value{
		"API_TOKEN": types.StringValue("token"),
		"SHARED":    types.StringValue("secret"),
	})

	got := secretsPayload(public, secret)

	// Every entry says which it is, so public values are shown; a name in both
	// attributes stays secret.
	want := []map[string]string{
		{"name": "API_TOKEN", "value": "token", "type": "secret"},
		{"name": "LOG_LEVEL", "value": "info", "type": "plain"},
		{"name": "SHARED", "value": "secret", "type": "secret"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		for key, value := range want[i] {
			if got[i][key] != value {
				t.Fatalf("entry %d: got %v, want %v", i, got[i], want[i])
			}
		}
	}
}

// With secrets_wo_version set, a plan made without the secret values follows the
// version and the public environment; configured values are still compared.
func TestDeploymentSecretsVersionPlan(t *testing.T) {
	ctx := context.Background()
	r := &DeploymentResource{}
	var schema resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schema)
	public := func(value string) types.Map {
		return types.MapValueMust(types.StringType, map[string]attr.Value{"PUBLIC": types.StringValue(value)})
	}
	withheld := types.MapNull(types.StringType)
	for _, tc := range []struct {
		name        string
		version     types.Int64
		environment types.Map
		secrets     types.Map
		changed     bool
		unknown     bool
	}{
		{"withheld, same version", types.Int64Value(1), public("a"), withheld, false, false},
		{"withheld, new version", types.Int64Value(2), public("a"), withheld, true, true},
		{"withheld, version removed", types.Int64Null(), public("a"), withheld, true, false},
		{"withheld, public value changed", types.Int64Value(1), public("b"), withheld, true, true},
		{"withheld, unknown version", types.Int64Unknown(), public("a"), withheld, true, true},
		{"supplied, same version", types.Int64Value(1), public("a"), types.MapValueMust(types.StringType, map[string]attr.Value{"KEY": types.StringValue("new")}), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := testDeploymentModel()
			model.SourceConfig.ResourceSpec = nil
			model.Secrets = types.MapNull(types.StringType)
			model.SecretsVersion = types.StringNull()
			model.SecretsWOVersion = types.Int64Value(1)
			model.EnvironmentVariables = public("a")
			model.SecretsHash = types.StringValue("old-hash")
			model.LatestRevisionID = types.StringValue(testRevisionID)
			state := tfsdk.State{Schema: schema.Schema}
			if diags := state.Set(ctx, model); diags.HasError() {
				t.Fatal(diags)
			}
			model.SecretsWOVersion = tc.version
			model.EnvironmentVariables = tc.environment
			model.Secrets = tc.secrets
			config := tfsdk.State{Schema: schema.Schema}
			if diags := config.Set(ctx, model); diags.HasError() {
				t.Fatal(diags)
			}
			model.Secrets = types.MapNull(types.StringType)
			planned := tfsdk.State{Schema: schema.Schema}
			if diags := planned.Set(ctx, model); diags.HasError() {
				t.Fatal(diags)
			}
			plan := tfsdk.Plan{Schema: schema.Schema, Raw: planned.Raw}
			response := resource.ModifyPlanResponse{Plan: plan}
			r.ModifyPlan(ctx, resource.ModifyPlanRequest{
				State: state, Plan: plan,
				Config: tfsdk.Config{Schema: schema.Schema, Raw: config.Raw},
			}, &response)
			if response.Diagnostics.HasError() {
				t.Fatal(response.Diagnostics)
			}
			var hash, revision types.String
			if diags := response.Plan.GetAttribute(ctx, path.Root("secrets_hash"), &hash); diags.HasError() {
				t.Fatal(diags)
			}
			if diags := response.Plan.GetAttribute(ctx, path.Root("latest_revision_id"), &revision); diags.HasError() {
				t.Fatal(diags)
			}
			if hash.IsUnknown() != tc.unknown || (hash.ValueString() != "old-hash") != tc.changed {
				t.Fatalf("planned digest %s, want changed=%t unknown=%t", hash, tc.changed, tc.unknown)
			}
			if revision.IsUnknown() != tc.changed {
				t.Fatal("revision metadata must become unknown exactly when the environment changes")
			}
		})
	}
}

func TestDeploymentSecretsVersionApply(t *testing.T) {
	config := testDeploymentModel()
	config.Secrets = types.MapNull(types.StringType)
	config.SecretsWOVersion = types.Int64Value(1)
	config.EnvironmentVariables = types.MapValueMust(types.StringType, map[string]attr.Value{"PUBLIC": types.StringValue("a")})

	plan := config
	plan.SecretsHash = types.StringValue("stored-hash")
	if err := setDeploymentSecrets(&plan, config); err != nil {
		t.Fatal(err)
	}
	if !plan.SecretsHash.Equal(types.StringValue("stored-hash")) {
		t.Fatal("a withheld environment replaced the stored digest")
	}
	if _, ok := revisionPayload(plan)["secrets"]; ok {
		t.Fatal("a revision without secret values must not replace the deployment's environment")
	}

	plan = config
	plan.SecretsHash = types.StringUnknown()
	if err := setDeploymentSecrets(&plan, config); err == nil {
		t.Fatal("an environment change was applied without the secret values")
	}

	config.Secrets = types.MapValueMust(types.StringType, map[string]attr.Value{"KEY": types.StringValue("value")})
	plan = config
	plan.SecretsHash = types.StringUnknown()
	if err := setDeploymentSecrets(&plan, config); err != nil || plan.SecretsHash.IsUnknown() {
		t.Fatal("supplied values did not resolve the digest at apply")
	}
	if got := mustAs[[]map[string]string](t, revisionPayload(plan)["secrets"]); len(got) != 2 {
		t.Fatalf("revision environment = %v, want the public and secret entries", got)
	}
}
