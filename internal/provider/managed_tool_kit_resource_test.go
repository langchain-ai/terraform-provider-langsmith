package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/langchain-ai/langsmith-go/option"
)

func managedToolKitTool(serverID, builtin, name, exposed string) attr.Value {
	return types.ObjectValueMust(managedToolKitToolTypes, map[string]attr.Value{
		"server_id":          nullableString(serverID),
		"builtin_server_key": nullableString(builtin),
		"tool_name":          types.StringValue(name),
		"exposed_name":       nullableString(exposed),
	})
}

func managedToolKitServer(serverID, builtin string, exclude ...string) attr.Value {
	excluded := make([]attr.Value, len(exclude))
	for i, name := range exclude {
		excluded[i] = types.StringValue(name)
	}
	return types.ObjectValueMust(managedToolKitServerTypes, map[string]attr.Value{
		"server_id":          nullableString(serverID),
		"builtin_server_key": nullableString(builtin),
		"exclude_tools":      types.SetValueMust(types.StringType, excluded),
	})
}

func managedToolKitServers(servers ...attr.Value) types.Set {
	return types.SetValueMust(types.ObjectType{AttrTypes: managedToolKitServerTypes}, servers)
}

func managedToolKitTestModel(tools ...attr.Value) managedToolKitModel {
	if len(tools) == 0 {
		tools = []attr.Value{managedToolKitTool("server-b", "", "search", ""), managedToolKitTool("server-a", "", "list", "List things")}
	}
	return managedToolKitModel{
		Name:             types.StringValue("Robin"),
		Description:      types.StringValue(""),
		ConnectionPolicy: types.StringValue("ALLOW_PARTIAL"),
		Tools:            types.SetValueMust(types.ObjectType{AttrTypes: managedToolKitToolTypes}, tools),
		Servers:          types.SetNull(types.ObjectType{AttrTypes: managedToolKitServerTypes}),
	}
}

func TestManagedToolKitLifecycle(t *testing.T) {
	for _, override := range []bool{false, true} {
		t.Run(map[bool]string{false: "provider workspace", true: "resource workspace"}[override], func(t *testing.T) {
			ctx := context.Background()
			model := managedToolKitTestModel()
			wantWorkspace, importID := "provider-workspace", "kit-id"
			if override {
				model.WorkspaceID = types.StringValue("resource-workspace")
				wantWorkspace, importID = "resource-workspace", "resource-workspace/kit-id"
			}
			kit := managedToolKitAPI{ID: "kit-id", Name: "Robin", ConnectionPolicy: "ALLOW_PARTIAL", Scope: "workspace", MCPPath: "/v1/managed-tools/kits/kit-id/mcp"}
			var calls []string
			r := &managedToolKitResource{client: newTagTestClientWithOptions(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if got := req.Header.Get("X-Tenant-Id"); got != wantWorkspace {
					t.Errorf("workspace = %q, want %q", got, wantWorkspace)
				}
				calls = append(calls, req.Method+" "+req.URL.Path)
				switch req.Method {
				case http.MethodPost:
					var payload map[string]json.RawMessage
					decodeJSON(t, req, &payload)
					if _, ok := payload["servers"]; ok {
						t.Error("a kit without servers must not send servers")
					}
					wantTools := `[{"server_id":"server-a","tool_name":"list","exposed_name":"List things"},{"server_id":"server-b","tool_name":"search"}]`
					if string(payload["scope"]) != `"workspace"` || string(payload["connection_policy"]) != `"ALLOW_PARTIAL"` || string(payload["tools"]) != wantTools {
						t.Errorf("create payload = %s", payload)
					}
					kit.Tools = []managedToolKitToolAPI{{ServerID: "server-b", ToolName: "search"}, {ServerID: "server-a", ToolName: "list", ExposedName: "List things"}}
					writeJSON(t, w, kit)
				case http.MethodPatch:
					var payload map[string]json.RawMessage
					decodeJSON(t, req, &payload)
					if _, ok := payload["scope"]; ok {
						t.Error("update must not send scope")
					}
					if _, ok := payload["servers"]; ok {
						t.Error("a kit without servers must not send servers")
					}
					var tools []managedToolKitToolAPI
					if err := json.Unmarshal(payload["tools"], &tools); err != nil {
						t.Fatal(err)
					}
					if len(tools) != 3 || string(payload["connection_policy"]) != `"REQUIRE_ALL"` || string(payload["description"]) != `"Bot tools"` {
						t.Errorf("update payload = %s", payload)
					}
					kit.Tools, kit.ConnectionPolicy, kit.Description = tools, "REQUIRE_ALL", "Bot tools"
					writeJSON(t, w, kit)
				case http.MethodGet:
					writeJSON(t, w, kit)
				case http.MethodDelete:
					w.WriteHeader(http.StatusNoContent)
				}
			}), option.WithTenantID("provider-workspace"))}
			state := managedToolTestState(t, r, &model)

			created := resource.CreateResponse{State: tfsdk.State{Schema: state.Schema}}
			r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan(state)}, &created)
			if created.Diagnostics.HasError() {
				t.Fatal(created.Diagnostics)
			}
			var createdModel managedToolKitModel
			if diags := created.State.Get(ctx, &createdModel); diags.HasError() {
				t.Fatal(diags)
			}
			if !createdModel.Tools.Equal(model.Tools) || createdModel.MCPPath.ValueString() != kit.MCPPath {
				t.Fatalf("created = %#v", createdModel)
			}

			next := createdModel
			next.Description = types.StringValue("Bot tools")
			next.ConnectionPolicy = types.StringValue("REQUIRE_ALL")
			next.Tools = types.SetValueMust(types.ObjectType{AttrTypes: managedToolKitToolTypes}, append(model.Tools.Elements(), managedToolKitTool("", "github", "get_issue", "")))
			plan := managedToolTestState(t, r, &next)
			updated := resource.UpdateResponse{State: created.State}
			r.Update(ctx, resource.UpdateRequest{Plan: tfsdk.Plan(plan), State: created.State}, &updated)
			if updated.Diagnostics.HasError() {
				t.Fatal(updated.Diagnostics)
			}

			imported := resource.ImportStateResponse{State: tfsdk.State{Schema: state.Schema, Raw: tftypes.NewValue(state.Raw.Type(), nil)}}
			r.ImportState(ctx, resource.ImportStateRequest{ID: importID}, &imported)
			if imported.Diagnostics.HasError() {
				t.Fatal(imported.Diagnostics)
			}
			read := resource.ReadResponse{State: imported.State}
			r.Read(ctx, resource.ReadRequest{State: imported.State}, &read)
			if read.Diagnostics.HasError() {
				t.Fatal(read.Diagnostics)
			}
			var actual managedToolKitModel
			if diags := read.State.Get(ctx, &actual); diags.HasError() {
				t.Fatal(diags)
			}
			if !actual.Tools.Equal(next.Tools) || actual.Description.ValueString() != "Bot tools" || !actual.WorkspaceID.Equal(model.WorkspaceID) {
				t.Fatalf("read = %#v", actual)
			}

			deleted := resource.DeleteResponse{State: read.State}
			r.Delete(ctx, resource.DeleteRequest{State: read.State}, &deleted)
			if deleted.Diagnostics.HasError() {
				t.Fatal(deleted.Diagnostics)
			}
			want := "POST /v1/managed-tools/kits,PATCH /v1/managed-tools/kits/kit-id,GET /v1/managed-tools/kits/kit-id,DELETE /v1/managed-tools/kits/kit-id"
			if got := strings.Join(calls, ","); got != want {
				t.Fatalf("calls = %s", got)
			}
		})
	}
}

func TestManagedToolKitReadFailures(t *testing.T) {
	for _, tc := range []struct {
		name, body             string
		status                 int
		wantError, wantRemoved bool
	}{
		{name: "external deletion", status: 404, body: `{"detail":"not found"}`, wantRemoved: true},
		{name: "forbidden", status: 403, body: `{"detail":"forbidden"}`, wantError: true},
		{name: "personal kit rejected", body: `{"id":"kit-id","scope":"personal","tools":[]}`, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &managedToolKitResource{client: newTagTestClientWithOptions(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = w.Write([]byte(tc.body))
			}), option.WithMaxRetries(0))}
			model := managedToolKitTestModel()
			model.ID = types.StringValue("kit-id")
			state := managedToolTestState(t, r, &model)
			response := resource.ReadResponse{State: state}
			r.Read(context.Background(), resource.ReadRequest{State: state}, &response)
			if response.Diagnostics.HasError() != tc.wantError || response.State.Raw.IsNull() != tc.wantRemoved {
				t.Fatalf("diagnostics=%v removed=%t", response.Diagnostics, response.State.Raw.IsNull())
			}
		})
	}
}

func TestManagedToolKitRejectsDuplicateTools(t *testing.T) {
	for _, tc := range []struct {
		name      string
		tools     []attr.Value
		wantError bool
	}{
		{name: "same tool, different label", tools: []attr.Value{managedToolKitTool("server-a", "", "list", ""), managedToolKitTool("server-a", "", "list", "Other")}, wantError: true},
		{name: "same name, different servers", tools: []attr.Value{managedToolKitTool("server-a", "", "list", ""), managedToolKitTool("server-b", "", "list", "")}},
		{name: "same name, server and builtin", tools: []attr.Value{managedToolKitTool("server-a", "", "list", ""), managedToolKitTool("", "server-a", "list", "")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &managedToolKitResource{}
			model := managedToolKitTestModel(tc.tools...)
			state := managedToolTestState(t, r, &model)
			response := resource.ValidateConfigResponse{}
			r.ValidateConfig(context.Background(), resource.ValidateConfigRequest{Config: tfsdk.Config(state)}, &response)
			if response.Diagnostics.HasError() != tc.wantError {
				t.Fatalf("diagnostics = %v", response.Diagnostics)
			}
		})
	}
}

func TestManagedToolKitValidatesServers(t *testing.T) {
	for _, tc := range []struct {
		name      string
		tools     types.Set
		servers   types.Set
		wantError bool
	}{
		{
			name:      "no tools or servers",
			tools:     types.SetNull(types.ObjectType{AttrTypes: managedToolKitToolTypes}),
			servers:   types.SetNull(types.ObjectType{AttrTypes: managedToolKitServerTypes}),
			wantError: true,
		},
		{
			name:      "empty tools and empty servers",
			tools:     types.SetValueMust(types.ObjectType{AttrTypes: managedToolKitToolTypes}, []attr.Value{}),
			servers:   managedToolKitServers(),
			wantError: true,
		},
		{
			name:    "empty tools next to servers",
			tools:   types.SetValueMust(types.ObjectType{AttrTypes: managedToolKitToolTypes}, []attr.Value{}),
			servers: managedToolKitServers(managedToolKitServer("server-a", "")),
		},
		{
			name:    "empty servers next to tools",
			tools:   types.SetValueMust(types.ObjectType{AttrTypes: managedToolKitToolTypes}, []attr.Value{managedToolKitTool("server-a", "", "search", "")}),
			servers: managedToolKitServers(),
		},
		{
			name:  "exclusion name not known until apply",
			tools: types.SetValueMust(types.ObjectType{AttrTypes: managedToolKitToolTypes}, []attr.Value{managedToolKitTool("server-a", "", "search", "")}),
			servers: managedToolKitServers(types.ObjectValueMust(managedToolKitServerTypes, map[string]attr.Value{
				"server_id":          types.StringValue("server-a"),
				"builtin_server_key": types.StringNull(),
				"exclude_tools":      types.SetValueMust(types.StringType, []attr.Value{types.StringUnknown()}),
			})),
		},
		{
			name:  "null exclusion name",
			tools: types.SetNull(types.ObjectType{AttrTypes: managedToolKitToolTypes}),
			servers: managedToolKitServers(types.ObjectValueMust(managedToolKitServerTypes, map[string]attr.Value{
				"server_id":          types.StringValue("server-a"),
				"builtin_server_key": types.StringNull(),
				"exclude_tools":      types.SetValueMust(types.StringType, []attr.Value{types.StringNull()}),
			})),
			wantError: true,
		},
		{
			name:    "servers only",
			tools:   types.SetNull(types.ObjectType{AttrTypes: managedToolKitToolTypes}),
			servers: managedToolKitServers(managedToolKitServer("server-a", "", "delete")),
		},
		{
			name:      "same server linked twice",
			tools:     types.SetNull(types.ObjectType{AttrTypes: managedToolKitToolTypes}),
			servers:   managedToolKitServers(managedToolKitServer("server-a", ""), managedToolKitServer("server-a", "", "delete")),
			wantError: true,
		},
		{
			name:      "tool excluded and linked",
			tools:     types.SetValueMust(types.ObjectType{AttrTypes: managedToolKitToolTypes}, []attr.Value{managedToolKitTool("server-a", "", "delete", "")}),
			servers:   managedToolKitServers(managedToolKitServer("server-a", "", "delete")),
			wantError: true,
		},
		{
			name:    "tool linked and its server linked whole",
			tools:   types.SetValueMust(types.ObjectType{AttrTypes: managedToolKitToolTypes}, []attr.Value{managedToolKitTool("server-a", "", "search", "Search")}),
			servers: managedToolKitServers(managedToolKitServer("server-a", "", "delete")),
		},
		{
			name:    "same name excluded from a built-in and linked from a server",
			tools:   types.SetValueMust(types.ObjectType{AttrTypes: managedToolKitToolTypes}, []attr.Value{managedToolKitTool("exa", "", "search", "")}),
			servers: managedToolKitServers(managedToolKitServer("", "exa", "search")),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &managedToolKitResource{}
			model := managedToolKitTestModel()
			model.Tools, model.Servers = tc.tools, tc.servers
			state := managedToolTestState(t, r, &model)
			response := resource.ValidateConfigResponse{}

			r.ValidateConfig(context.Background(), resource.ValidateConfigRequest{Config: tfsdk.Config(state)}, &response)

			if response.Diagnostics.HasError() != tc.wantError {
				t.Fatalf("diagnostics = %v", response.Diagnostics)
			}
		})
	}
}

func TestManagedToolKitServersLifecycle(t *testing.T) {
	ctx := context.Background()
	var payloads []map[string]json.RawMessage
	kit := managedToolKitAPI{ID: "kit-id", Name: "Robin", ConnectionPolicy: "ALLOW_PARTIAL", Scope: "workspace", MCPPath: "/v1/managed-tools/kits/kit-id/mcp"}
	r := &managedToolKitResource{client: newTagTestClientWithOptions(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.Method {
		case http.MethodPost, http.MethodPatch:
			var payload map[string]json.RawMessage
			decodeJSON(t, req, &payload)
			payloads = append(payloads, payload)
			if err := json.Unmarshal(payload["tools"], &kit.Tools); err != nil {
				t.Fatal(err)
			}
			var servers []managedToolKitServerAPI
			if err := json.Unmarshal(payload["servers"], &servers); err != nil {
				t.Fatal(err)
			}
			kit.Servers = nil
			for i := len(servers) - 1; i >= 0; i-- {
				server := servers[i]
				slices.Reverse(server.ExcludeTools)
				kit.Servers = append(kit.Servers, server)
			}
			writeJSON(t, w, struct {
				managedToolKitAPI
				Servers []map[string]any `json:"servers"`
			}{kit, managedToolKitServersWithPrefix(kit.Servers)})
		case http.MethodGet:
			writeJSON(t, w, kit)
		}
	}), option.WithTenantID("provider-workspace"))}
	model := managedToolKitTestModel()
	model.Tools = types.SetNull(types.ObjectType{AttrTypes: managedToolKitToolTypes})
	model.Servers = managedToolKitServers(
		managedToolKitServer("server-b", ""),
		managedToolKitServer("", "exa", "search", "answer"),
	)
	state := managedToolTestState(t, r, &model)

	created := resource.CreateResponse{State: tfsdk.State{Schema: state.Schema}}
	r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan(state)}, &created)
	if created.Diagnostics.HasError() {
		t.Fatal(created.Diagnostics)
	}
	read := resource.ReadResponse{State: created.State}
	r.Read(ctx, resource.ReadRequest{State: created.State}, &read)
	if read.Diagnostics.HasError() {
		t.Fatal(read.Diagnostics)
	}
	var readModel managedToolKitModel
	if diags := read.State.Get(ctx, &readModel); diags.HasError() {
		t.Fatal(diags)
	}
	next := readModel
	next.Tools = types.SetValueMust(types.ObjectType{AttrTypes: managedToolKitToolTypes}, []attr.Value{managedToolKitTool("server-b", "", "search", "")})
	next.Servers = types.SetNull(types.ObjectType{AttrTypes: managedToolKitServerTypes})
	plan := managedToolTestState(t, r, &next)
	updated := resource.UpdateResponse{State: read.State}
	r.Update(ctx, resource.UpdateRequest{Plan: tfsdk.Plan(plan), State: read.State}, &updated)
	if updated.Diagnostics.HasError() {
		t.Fatal(updated.Diagnostics)
	}
	var updatedModel managedToolKitModel
	if diags := updated.State.Get(ctx, &updatedModel); diags.HasError() {
		t.Fatal(diags)
	}

	if want := `[{"builtin_server_key":"exa","exclude_tools":["answer","search"]},{"server_id":"server-b","exclude_tools":[]}]`; string(payloads[0]["servers"]) != want {
		t.Errorf("create servers = %s, want %s", payloads[0]["servers"], want)
	}
	if !readModel.Servers.Equal(model.Servers) || !readModel.Tools.IsNull() {
		t.Errorf("read after create = servers %s, tools %s; want the planned servers and no tools", readModel.Servers, readModel.Tools)
	}
	if string(payloads[1]["servers"]) != `[]` {
		t.Errorf("update servers = %s, want [] to unlink every server", payloads[1]["servers"])
	}
	if !updatedModel.Servers.IsNull() {
		t.Errorf("servers after unlinking = %s, want null", updatedModel.Servers)
	}
}

func TestManagedToolKitProtocolPlanning(t *testing.T) {
	ctx := context.Background()
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	r := &managedToolKitResource{}
	prior := managedToolKitTestModel()
	prior.ID = types.StringValue("kit-id")
	prior.MCPPath = types.StringValue("/v1/managed-tools/kits/kit-id/mcp")
	priorState := managedToolTestState(t, r, &prior)
	dynamic := func(state tfsdk.State) *tfprotov6.DynamicValue {
		value, err := tfprotov6.NewDynamicValue(state.Raw.Type(), state.Raw)
		if err != nil {
			t.Fatal(err)
		}
		return &value
	}
	config := prior
	config.ID = types.StringNull()
	config.MCPPath = types.StringNull()
	config.Description = types.StringNull()
	config.ConnectionPolicy = types.StringNull()
	response, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         "langsmith_managed_tool_kit",
		PriorState:       dynamic(priorState),
		ProposedNewState: dynamic(priorState),
		Config:           dynamic(managedToolTestState(t, r, &config)),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, diagnostic := range response.Diagnostics {
		if diagnostic.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("plan diagnostic: %s: %s", diagnostic.Summary, diagnostic.Detail)
		}
	}
	planned, err := response.PlannedState.Unmarshal(priorState.Raw.Type())
	if err != nil {
		t.Fatal(err)
	}
	if !planned.Equal(priorState.Raw) || len(response.RequiresReplace) != 0 {
		t.Fatalf("no-op plan changed state: %s; replacement=%v", planned, response.RequiresReplace)
	}
}

func managedToolKitServersWithPrefix(servers []managedToolKitServerAPI) []map[string]any {
	withPrefix := make([]map[string]any, 0, len(servers))
	for _, server := range servers {
		entry := map[string]any{"exclude_tools": server.ExcludeTools, "mcp_name_prefix": "prefix_" + server.ServerID + server.BuiltinServerKey}
		if server.ServerID != "" {
			entry["server_id"] = server.ServerID
		}
		if server.BuiltinServerKey != "" {
			entry["builtin_server_key"] = server.BuiltinServerKey
		}
		withPrefix = append(withPrefix, entry)
	}
	return withPrefix
}

func TestManagedToolKitKeepsPlannedServerIDCase(t *testing.T) {
	previous := managedToolKitTestModel()
	previous.Servers = managedToolKitServers(managedToolKitServer("0195A1B2-C3D4-7E5F-8A9B-0C1D2E3F4A5B", ""))
	kit := managedToolKitAPI{
		ID:      "kit-id",
		Scope:   "workspace",
		Tools:   []managedToolKitToolAPI{{ServerID: "server-a", ToolName: "list", ExposedName: "List things"}, {ServerID: "server-b", ToolName: "search"}},
		Servers: []managedToolKitServerAPI{{ServerID: "0195a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b", ExcludeTools: []string{}}},
	}

	next, err := managedToolKitModelFromAPI(kit, previous)

	if err != nil {
		t.Fatal(err)
	}
	if !next.Servers.Equal(previous.Servers) {
		t.Fatalf("servers = %s, want the planned %s", next.Servers, previous.Servers)
	}
}
