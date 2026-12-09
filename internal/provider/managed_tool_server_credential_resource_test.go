package provider

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/langchain-ai/langsmith-go/option"
)

func TestManagedToolServerCredentialLifecycle(t *testing.T) {
	ctx := context.Background()
	var calls, bodies []string
	status, connectionType := "connected", "secret"
	r := &managedToolServerCredentialResource{client: newTagTestClientWithOptions(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if got := req.Header.Get("X-Tenant-Id"); got != "resource-workspace" {
			t.Errorf("workspace = %q", got)
		}
		query := req.URL.Query()
		if query.Get("credential_owner_type") != "workspace" || query.Get("credential_owner_id") != "resource-workspace" {
			t.Errorf("%s %s owner = %q/%q", req.Method, req.URL.Path, query.Get("credential_owner_type"), query.Get("credential_owner_id"))
		}
		calls = append(calls, req.Method+" "+req.URL.Path)
		switch req.Method {
		case http.MethodPut:
			var payload struct {
				Fields map[string]string `json:"fields"`
			}
			decodeJSON(t, req, &payload)
			bodies = append(bodies, payload.Fields["DD_API_KEY"]+"+"+payload.Fields["DD_APPLICATION_KEY"])
			writeJSON(t, w, map[string]any{"id": "server-id"})
		case http.MethodGet:
			writeJSON(t, w, map[string]any{"items": []map[string]any{
				{"id": "other-server", "has_credential": true, "credential_status": "connected", "connection": map[string]any{"type": "secret"}},
				{"id": "server-id", "has_credential": status == "connected", "credential_status": status, "connection": map[string]any{"type": connectionType}},
			}})
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		}
	}), option.WithTenantID("provider-workspace"))}
	fields := func(api, app string) types.Map {
		return types.MapValueMust(types.StringType, map[string]attr.Value{
			"DD_API_KEY":         types.StringValue(api),
			"DD_APPLICATION_KEY": types.StringValue(app),
		})
	}
	model := managedToolServerCredentialModel{
		ServerID:    types.StringValue("server-id"),
		WorkspaceID: types.StringValue("resource-workspace"),
		Fields:      fields("a1", "b1"),
		FieldsWO:    types.MapNull(types.StringType),
	}
	state := managedToolTestState(t, r, &model)

	created := resource.CreateResponse{State: tfsdk.State{Schema: state.Schema}}
	r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan(state)}, &created)
	if created.Diagnostics.HasError() {
		t.Fatal(created.Diagnostics)
	}
	var createdModel managedToolServerCredentialModel
	if diags := created.State.Get(ctx, &createdModel); diags.HasError() {
		t.Fatal(diags)
	}
	if createdModel.ID.ValueString() != "resource-workspace/server-id" {
		t.Fatalf("id = %s", createdModel.ID)
	}

	read := resource.ReadResponse{State: created.State}
	r.Read(ctx, resource.ReadRequest{State: created.State}, &read)
	if read.Diagnostics.HasError() || read.State.Raw.IsNull() {
		t.Fatalf("read diagnostics=%v removed=%t", read.Diagnostics, read.State.Raw.IsNull())
	}
	var readModel managedToolServerCredentialModel
	if diags := read.State.Get(ctx, &readModel); diags.HasError() {
		t.Fatal(diags)
	}
	if !readModel.Fields.Equal(model.Fields) {
		t.Fatal("read must keep configured fields")
	}

	rotated := createdModel
	rotated.Fields = fields("a2", "b2")
	plan := managedToolTestState(t, r, &rotated)
	updated := resource.UpdateResponse{State: read.State}
	r.Update(ctx, resource.UpdateRequest{Plan: tfsdk.Plan(plan), State: read.State}, &updated)
	if updated.Diagnostics.HasError() {
		t.Fatal(updated.Diagnostics)
	}

	readAs := func(s, c string) resource.ReadResponse {
		status, connectionType = s, c
		got := resource.ReadResponse{State: updated.State}
		r.Read(ctx, resource.ReadRequest{State: updated.State}, &got)
		return got
	}
	// LangSmith couldn't check the credential: keep it and report the error,
	// so an outage never plans a rewrite.
	if got := readAs("unavailable", "secret"); !got.Diagnostics.HasError() || got.State.Raw.IsNull() {
		t.Fatalf("unavailable diagnostics=%v removed=%t", got.Diagnostics, got.State.Raw.IsNull())
	}
	// A server that reports no workspace credential, for example because it
	// was replaced, drops out of state so the next apply stores it again.
	if got := readAs("needs_connect", "secret"); got.Diagnostics.HasError() || !got.State.Raw.IsNull() {
		t.Fatalf("needs_connect diagnostics=%v removed=%t", got.Diagnostics, got.State.Raw.IsNull())
	}
	// Another kind of credential, such as a client-credentials OAuth token, is
	// never adopted.
	if got := readAs("connected", "oauth"); !got.Diagnostics.HasError() {
		t.Fatal("an OAuth server's credential must not be adopted")
	}

	deleted := resource.DeleteResponse{State: updated.State}
	r.Delete(ctx, resource.DeleteRequest{State: updated.State}, &deleted)
	if deleted.Diagnostics.HasError() {
		t.Fatal(deleted.Diagnostics)
	}
	path := "/v1/managed-tools/servers/server-id/credential"
	list := ",GET /v1/managed-tools/servers"
	want := "PUT " + path + list + ",PUT " + path + list + list + list + ",DELETE " + path
	if got := strings.Join(calls, ","); got != want {
		t.Fatalf("calls = %s", got)
	}
	if strings.Join(bodies, ",") != "a1+b1,a2+b2" {
		t.Fatalf("bodies = %v", bodies)
	}
}

// A workspace credential set through fields_wo is written from configuration,
// keeps only its version in state, and fails to write while withheld.
func TestManagedToolServerCredentialWriteOnlyFields(t *testing.T) {
	ctx := context.Background()
	var bodies []string
	r := &managedToolServerCredentialResource{client: newTagTestClientWithOptions(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var payload struct {
			Fields map[string]string `json:"fields"`
		}
		decodeJSON(t, req, &payload)
		bodies = append(bodies, payload.Fields["DD_API_KEY"])
		writeJSON(t, w, map[string]any{"id": "server-id"})
	}))}
	model := managedToolServerCredentialModel{
		ServerID:        types.StringValue("server-id"),
		WorkspaceID:     types.StringValue("resource-workspace"),
		Fields:          types.MapNull(types.StringType),
		FieldsWO:        types.MapNull(types.StringType),
		FieldsWOVersion: types.Int64Value(7),
	}
	plan := managedToolTestState(t, r, &model)
	withheld := tfsdk.Config(plan)
	model.FieldsWO = types.MapValueMust(types.StringType, map[string]attr.Value{"DD_API_KEY": types.StringValue("hidden")})
	supplied := tfsdk.Config(managedToolTestState(t, r, &model))

	created := resource.CreateResponse{State: tfsdk.State{Schema: plan.Schema}}
	r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan(plan), Config: supplied}, &created)
	if created.Diagnostics.HasError() {
		t.Fatal(created.Diagnostics)
	}
	var state managedToolServerCredentialModel
	if diags := created.State.Get(ctx, &state); diags.HasError() {
		t.Fatal(diags)
	}
	if !state.FieldsWO.IsNull() || !state.Fields.IsNull() || state.FieldsWOVersion.ValueInt64() != 7 {
		t.Fatalf("state must keep only the version: fields=%v fields_wo=%v", state.Fields, state.FieldsWO)
	}
	failed := resource.UpdateResponse{State: created.State}
	r.Update(ctx, resource.UpdateRequest{Plan: tfsdk.Plan(plan), State: created.State, Config: withheld}, &failed)
	if !failed.Diagnostics.HasError() || !strings.Contains(failed.Diagnostics.Errors()[0].Detail(), "fields_wo must be set") {
		t.Fatalf("withheld fields_wo must fail the write: %v", failed.Diagnostics)
	}
	if strings.Join(bodies, ",") != "hidden" {
		t.Fatalf("bodies = %v", bodies)
	}
}
