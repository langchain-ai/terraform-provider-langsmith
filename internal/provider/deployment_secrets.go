package provider

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("secrets"), &secrets)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("secrets_wo_version"), &version)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("environment_variables"), &environment)...)
	var previous types.String
	priorEnvironment := types.MapNull(types.StringType)
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("secrets_hash"), &previous)...)
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("environment_variables"), &priorEnvironment)...)
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("secrets_wo_version"), &previousVersion)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	hash, err := deploymentSecretsHash(environment, secrets)
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("secrets"), "Invalid Deployment Secrets", err.Error())
		return
	}
	managed := !secrets.IsNull() || !environment.IsNull()
	if !version.IsNull() && secrets.IsNull() {
		// The secret values were withheld, as in a plan that does not read them.
		// The stored digest stands for them until the version or the public
		// environment changes; then the digest is known only at apply.
		managed = true
		hash = types.StringUnknown()
		if !req.State.Raw.IsNull() && version.Equal(previousVersion) && environment.Equal(priorEnvironment) &&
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
	if managed && (!hash.Equal(previous) || publicEnvironmentChanged(priorEnvironment, environment, secrets, previous)) {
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
