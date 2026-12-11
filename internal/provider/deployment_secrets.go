package provider

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type deploymentSecretAPI struct {
	Name  string  `json:"name"`
	Value *string `json:"value"`
	// Type is "plain" or "secret"; anything but "plain" is read as secret.
	Type string `json:"type,omitempty"`
	// Build is nil when the API predates build variables.
	Build *bool `json:"build,omitempty"`
}

// buildVariablesChanged reports a configured build set that differs from
// state. A null plan leaves the stored settings alone.
// buildVariablesChanged reports a build set change that needs a revision. With
// a known empty environment there is nothing to classify, so the new set is
// only recorded in state.
func buildVariablesChanged(state, plan types.Set, environment, secrets types.Map, withheld bool) bool {
	if plan.IsNull() || plan.IsUnknown() || state.Equal(plan) {
		return false
	}
	return withheld || !environmentKnownEmpty(environment, secrets)
}

func environmentKnownEmpty(maps ...types.Map) bool {
	for _, m := range maps {
		if m.IsUnknown() || len(m.Elements()) > 0 {
			return false
		}
	}
	return true
}

// deploymentAPIBuildVariables returns the names the API marks as build
// variables among those Terraform manages: the previous build set and the keys
// of the configured maps. Names Terraform never sent, such as credentials the
// platform keeps on a revision, stay out. False when any entry omits the setting.
func deploymentAPIBuildVariables(secrets []deploymentSecretAPI, previous deploymentResourceModel) (types.Set, bool) {
	managed := map[string]bool{}
	for _, name := range previous.BuildVariables.Elements() {
		if text, ok := name.(types.String); ok {
			managed[text.ValueString()] = true
		}
	}
	for _, m := range []types.Map{previous.EnvironmentVariables, previous.Secrets} {
		for name := range m.Elements() {
			managed[name] = true
		}
	}
	names := make([]attr.Value, 0)
	for _, secret := range secrets {
		if secret.Build == nil {
			return types.SetNull(types.StringType), false
		}
		if *secret.Build && managed[secret.Name] {
			names = append(names, types.StringValue(secret.Name))
		}
	}
	return types.SetValueMust(types.StringType, names), true
}

// validateBuildVariables rejects build names that neither map declares. The
// check is skipped while a map or name is unknown, or while secrets are
// withheld (secrets_wo_version without secrets), since the keys are not known.
func validateBuildVariables(build types.Set, environment, secrets types.Map, withheld bool) error {
	if build.IsNull() || build.IsUnknown() || withheld || environment.IsUnknown() || secrets.IsUnknown() {
		return nil
	}
	if environment.IsNull() && secrets.IsNull() {
		return errors.New("build_variables requires environment_variables or secrets, because build settings are sent with the environment")
	}
	env, sec := environment.Elements(), secrets.Elements()
	var missing []string
	for _, name := range build.Elements() {
		text, ok := name.(types.String)
		if !ok || text.IsUnknown() {
			continue
		}
		_, inEnv := env[text.ValueString()]
		_, inSec := sec[text.ValueString()]
		if !inEnv && !inSec {
			missing = append(missing, text.ValueString())
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("build_variables names %s, which are not keys of environment_variables or secrets", strings.Join(missing, ", "))
	}
	return nil
}

// maskedSecretValue stands in for a stored value the caller can't read. Reads
// return it exactly.
const maskedSecretValue = "***"

func isMaskedSecretValue(value string) bool {
	return value == maskedSecretValue
}

func deploymentAPISecretsMasked(secrets []deploymentSecretAPI) bool {
	for _, secret := range secrets {
		if secret.Value != nil && isMaskedSecretValue(*secret.Value) {
			return true
		}
	}
	return false
}

// publicEnvironmentChanged reports a declared public value that state lacks or
// holds with a different value. A masked read keeps the previous digest, so a
// value the API still returns can drift, or a key can be deleted, while the
// digest matches.
//
// It also reports a key state holds as public that the plan no longer declares
// public. The digest covers names and values only, so moving a key between
// the maps with the same value keeps it, but the API must store the new type.
// A null public map in the plan is empty when secrets are still managed, and
// a null one in state is empty once state holds a digest (stateDigest): every
// value was in secrets, or the deployment was imported with its values typed
// on the server.
func publicEnvironmentChanged(state, plan, secrets types.Map, stateDigest types.String) bool {
	if state.IsNull() && !stateDigest.IsNull() && !stateDigest.IsUnknown() {
		state = types.MapValueMust(types.StringType, map[string]attr.Value{})
	}
	if state.IsNull() || state.IsUnknown() || plan.IsUnknown() || secrets.IsUnknown() {
		return false
	}
	if plan.IsNull() && secrets.IsNull() {
		return false
	}
	current := state.Elements()
	planned := plan.Elements()
	for name, value := range planned {
		if prior, ok := current[name]; !value.IsUnknown() && (!ok || !prior.Equal(value)) {
			return true
		}
	}
	for name := range current {
		if _, ok := planned[name]; !ok {
			return true
		}
	}
	return false
}

func (r *DeploymentResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	r.modifyAgentTargetPlan(ctx, req, resp)
	if resp.Diagnostics.HasError() {
		return
	}
	var secrets, environment types.Map
	var version, previousVersion types.Int64
	build, priorBuild := types.SetNull(types.StringType), types.SetNull(types.StringType)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("build_variables"), &build)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("secrets"), &secrets)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("secrets_wo_version"), &version)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("environment_variables"), &environment)...)
	var previous types.String
	priorEnvironment := types.MapNull(types.StringType)
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("secrets_hash"), &previous)...)
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("environment_variables"), &priorEnvironment)...)
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("secrets_wo_version"), &previousVersion)...)
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("build_variables"), &priorBuild)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	withheld := !version.IsNull() && secrets.IsNull()
	if err := validateBuildVariables(build, environment, secrets, withheld); err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("build_variables"), "Invalid Build Variables", err.Error())
		return
	}
	buildChanged := buildVariablesChanged(priorBuild, build, environment, secrets, withheld)
	hash, err := deploymentSecretsHash(environment, secrets)
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("secrets"), "Invalid Deployment Secrets", err.Error())
		return
	}
	managed := !secrets.IsNull() || !environment.IsNull()
	if !version.IsNull() && secrets.IsNull() {
		// The secret values were withheld, as in a plan that does not read them.
		// The stored digest stands for them until the version, the public
		// environment, or build_variables changes; then the digest is known only
		// at apply.
		managed = true
		hash = types.StringUnknown()
		if !req.State.Raw.IsNull() && version.Equal(previousVersion) && environment.Equal(priorEnvironment) && !buildChanged &&
			!previous.IsNull() && !previous.IsUnknown() {
			hash = previous
		}
	}
	if !managed {
		hash = previous
		if req.State.Raw.IsNull() {
			hash = types.StringUnknown()
		}
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("secrets_hash"), hash)...)
	if managed && (!hash.Equal(previous) || publicEnvironmentChanged(priorEnvironment, environment, secrets, previous) || buildChanged) {
		// Write-only edits do not cause the framework to invalidate computed
		// fields. A revision will change them even when every other input matches.
		for _, name := range []string{"updated_at", "status", "latest_revision_id", "active_revision_id", "latest_revision_status"} {
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(name), types.StringUnknown())...)
		}
	}
}

func deploymentSecretsHash(maps ...types.Map) (types.String, error) {
	values := make(map[string]string)
	unknown := false
	managed := false
	for _, m := range maps {
		managed = managed || !m.IsNull()
		unknown = unknown || m.IsUnknown()
		for name, value := range m.Elements() {
			text, ok := value.(types.String)
			if !ok || text.IsNull() || name == "" {
				return types.StringNull(), errors.New("environment entries must have non-empty names and non-null string values")
			}
			if _, duplicate := values[name]; duplicate {
				return types.StringNull(), errors.New("environment_variables and secrets must not contain overlapping keys")
			}
			if strings.TrimSpace(text.ValueString()) == maskedSecretValue {
				// The API trims a written value and keeps the stored one for the
				// mask, while state would record the mask.
				return types.StringNull(), fmt.Errorf("%s is set to %q, which is reserved for values the API masks on read; set the real value", name, maskedSecretValue)
			}
			unknown = unknown || text.IsUnknown()
			values[name] = text.ValueString()
		}
	}
	if !managed {
		return types.StringNull(), nil
	}
	if unknown {
		return types.StringUnknown(), nil
	}
	return deploymentEnvironmentHash(values), nil
}

func deploymentEnvironmentHash(values map[string]string) types.String {
	// encoding/json sorts map keys and preserves string boundaries, so key
	// order cannot cause drift and ambiguous concatenations cannot collide.
	encoded, _ := json.Marshal(values)
	return types.StringValue(fmt.Sprintf("%x", sha256.Sum256(encoded)))
}

func deploymentAPISecretsHash(secrets []deploymentSecretAPI) (types.String, error) {
	values := make(map[string]string, len(secrets))
	for _, secret := range secrets {
		_, duplicate := values[secret.Name]
		if secret.Name == "" || secret.Value == nil || duplicate {
			return types.StringNull(), errors.New("the deployment API returned an incomplete or duplicate environment entry; cannot compare secrets")
		}
		values[secret.Name] = *secret.Value
	}
	return deploymentEnvironmentHash(values), nil
}

func setDeploymentSecrets(plan *deploymentResourceModel, config deploymentResourceModel) error {
	plan.Secrets = config.Secrets
	if !config.SecretsWOVersion.IsNull() && config.Secrets.IsNull() {
		if plan.SecretsHash.IsNull() || plan.SecretsHash.IsUnknown() {
			return errors.New("secrets must be supplied to apply this plan: secrets_wo_version or environment_variables changed, or the deployment is new, so the combined environment has to be sent")
		}
		// The plan kept the stored digest: leave the deployment's environment as it is.
		plan.withholdEnvironment = true
		return nil
	}
	// The plan skips this check while a map is unknown or secrets are withheld;
	// every key is known here, before any request.
	if err := validateBuildVariables(plan.BuildVariables, plan.EnvironmentVariables, config.Secrets, false); err != nil {
		return err
	}
	if config.Secrets.IsNull() && plan.EnvironmentVariables.IsNull() {
		return nil
	}
	hash, err := deploymentSecretsHash(plan.EnvironmentVariables, config.Secrets)
	if err != nil {
		return err
	}
	if hash.IsUnknown() {
		return errors.New("environment values must be known at apply time")
	}
	if !plan.SecretsHash.IsNull() && !plan.SecretsHash.IsUnknown() && !plan.SecretsHash.Equal(hash) {
		return errors.New("environment values changed after planning; create a new plan before applying")
	}
	plan.SecretsHash = hash
	return nil
}
