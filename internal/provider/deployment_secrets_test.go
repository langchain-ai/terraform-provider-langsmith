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

	got := secretsPayload(public, secret, types.SetNull(types.StringType))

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
	if got := mustAs[[]map[string]any](t, revisionPayload(plan)["secrets"]); len(got) != 2 {
		t.Fatalf("revision environment = %v, want the public and secret entries", got)
	}
}

func buildSet(names ...string) types.Set {
	values := make([]attr.Value, 0, len(names))
	for _, name := range names {
		values = append(values, types.StringValue(name))
	}
	return types.SetValueMust(types.StringType, values)
}

func TestSecretsPayloadMarksBuildVariablesOnlyWhenManaged(t *testing.T) {
	public := types.MapValueMust(types.StringType, map[string]attr.Value{"LOG_LEVEL": types.StringValue("info")})
	secret := types.MapValueMust(types.StringType, map[string]attr.Value{"NPM_TOKEN": types.StringValue("token")})

	for _, entry := range secretsPayload(public, secret, types.SetNull(types.StringType)) {
		if _, ok := entry["build"]; ok {
			t.Fatalf("unmanaged build_variables must leave build unset: %v", entry)
		}
	}
	got := map[string]any{}
	for _, entry := range secretsPayload(public, secret, buildSet("NPM_TOKEN")) {
		got[mustAs[string](t, entry["name"])] = entry["build"]
	}
	if got["NPM_TOKEN"] != true || got["LOG_LEVEL"] != false {
		t.Fatalf("listed names must be build variables and the rest runtime: %v", got)
	}
	for _, entry := range secretsPayload(public, secret, buildSet()) {
		if entry["build"] != false {
			t.Fatalf("an empty set must mark every variable runtime: %v", entry)
		}
	}
}

func TestDeploymentBuildVariablesPlan(t *testing.T) {
	ctx := context.Background()
	r := &DeploymentResource{}
	base := testDeploymentModel()
	base.SourceConfig.ResourceSpec.Annotations = types.MapNull(types.StringType)
	base.EnvironmentVariables = types.MapValueMust(types.StringType, map[string]attr.Value{"LOG_LEVEL": types.StringValue("info")})
	base.SecretsHash, _ = deploymentSecretsHash(base.EnvironmentVariables, base.Secrets)
	base.LatestRevisionID = types.StringValue(testRevisionID)
	for _, tc := range []struct {
		name     string
		state    types.Set
		config   types.Set
		invalid  bool
		revision bool
	}{
		{"unmanaged", types.SetNull(types.StringType), types.SetNull(types.StringType), false, false},
		{"unchanged", buildSet("API_KEY"), buildSet("API_KEY"), false, false},
		{"added", types.SetNull(types.StringType), buildSet("API_KEY"), false, true},
		{"changed", buildSet("API_KEY"), buildSet("API_KEY", "LOG_LEVEL"), false, true},
		{"emptied", buildSet("API_KEY"), buildSet(), false, true},
		{"removed from config", buildSet("API_KEY"), types.SetNull(types.StringType), false, false},
		{"unknown name", types.SetNull(types.StringType), buildSet("MISSING"), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, config := base, base
			state.BuildVariables, config.BuildVariables = tc.state, tc.config
			response := modifyDeploymentPlan(t, r, state, config)
			if response.Diagnostics.HasError() != tc.invalid {
				t.Fatalf("plan error: %v, want error %t", response.Diagnostics, tc.invalid)
			}
			if tc.invalid {
				return
			}
			var revision types.String
			if diags := response.Plan.GetAttribute(ctx, path.Root("latest_revision_id"), &revision); diags.HasError() {
				t.Fatal(diags)
			}
			if revision.IsUnknown() != tc.revision {
				t.Fatalf("plan shows a revision: %t, want %t", revision.IsUnknown(), tc.revision)
			}
			if revisionChanged(state, config) != tc.revision {
				t.Fatalf("apply creates a revision: %t, want %t", !tc.revision, tc.revision)
			}
		})
	}
}

func TestDeploymentBuildVariablesValidation(t *testing.T) {
	public := types.MapValueMust(types.StringType, map[string]attr.Value{"LOG_LEVEL": types.StringValue("info")})
	secret := types.MapValueMust(types.StringType, map[string]attr.Value{"NPM_TOKEN": types.StringValue("token")})
	none := types.MapNull(types.StringType)
	for _, tc := range []struct {
		name     string
		build    types.Set
		public   types.Map
		secret   types.Map
		withheld bool
		invalid  bool
	}{
		{"names from both maps", buildSet("LOG_LEVEL", "NPM_TOKEN"), public, secret, false, false},
		{"undeclared name", buildSet("LOG_LEVEL", "OTHER"), public, secret, false, true},
		{"no environment managed", buildSet(), none, none, false, true},
		{"withheld secrets", buildSet("NPM_TOKEN"), public, none, true, false},
		{"unknown secrets", buildSet("NPM_TOKEN"), public, types.MapUnknown(types.StringType), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateBuildVariables(tc.build, tc.public, tc.secret, tc.withheld); (err != nil) != tc.invalid {
				t.Fatalf("got %v, want error %t", err, tc.invalid)
			}
		})
	}
}

func TestDeploymentBuildVariablesValidatedAtApply(t *testing.T) {
	// The plan could not check names against write-only secrets; apply must,
	// before any request.
	config := testDeploymentModel()
	config.EnvironmentVariables = types.MapValueMust(types.StringType, map[string]attr.Value{"LOG_LEVEL": types.StringValue("info")})
	config.Secrets = types.MapValueMust(types.StringType, map[string]attr.Value{"NPM_TOKEN": types.StringValue("token")})
	for _, tc := range []struct {
		name    string
		build   types.Set
		invalid bool
	}{
		{"declared", buildSet("NPM_TOKEN"), false},
		{"typo", buildSet("NPM_TOKN"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := config
			plan.BuildVariables = tc.build
			plan.SecretsHash = types.StringUnknown()
			if err := setDeploymentSecrets(&plan, config); (err != nil) != tc.invalid {
				t.Fatalf("got %v, want error %t", err, tc.invalid)
			}
		})
	}
}

func TestDeploymentBuildVariablesOnEmptyEnvironment(t *testing.T) {
	ctx := context.Background()
	r := &DeploymentResource{}
	state := testDeploymentModel()
	state.SourceConfig.ResourceSpec.Annotations = types.MapNull(types.StringType)
	state.EnvironmentVariables = types.MapValueMust(types.StringType, map[string]attr.Value{})
	state.Secrets = types.MapNull(types.StringType)
	state.SecretsHash, _ = deploymentSecretsHash(state.EnvironmentVariables, state.Secrets)
	state.LatestRevisionID = types.StringValue(testRevisionID)
	state.BuildVariables = types.SetNull(types.StringType)
	config := state
	config.BuildVariables = buildSet()

	response := modifyDeploymentPlan(t, r, state, config)
	if response.Diagnostics.HasError() {
		t.Fatal(response.Diagnostics)
	}
	var revision types.String
	if diags := response.Plan.GetAttribute(ctx, path.Root("latest_revision_id"), &revision); diags.HasError() {
		t.Fatal(diags)
	}
	if revision.IsUnknown() || revisionChanged(state, config) {
		t.Fatal("an empty build set on an empty environment asked for a revision the API would reject")
	}
}
