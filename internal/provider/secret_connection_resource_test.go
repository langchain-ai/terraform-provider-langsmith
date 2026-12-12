package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/langchain-ai/langsmith-go"
	"github.com/langchain-ai/langsmith-go/option"
)

const (
	testSecretConnectionID = "0193f4d0-93f5-7c48-a2f4-1e37b23cbd83"
	testSecretCredentialID = "0193f4d0-93f5-7c48-a2f4-1e37b23cbd84"
	testSecretOwnerID      = "0193f4d0-93f5-7c48-a2f4-1e37b23cbd85"
)

func secretConnectionTestResource(t *testing.T, handler http.HandlerFunc) *secretConnectionResource {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return &secretConnectionResource{client: langsmith.NewClient(option.WithBaseURL(server.URL), option.WithAPIKey("test-key"), option.WithTenantID("provider-workspace"), option.WithMaxRetries(0))}
}

func secretConnectionTestModel() secretConnectionModel {
	return secretConnectionModel{
		ID: types.StringUnknown(), CredentialID: types.StringUnknown(), WorkspaceID: types.StringNull(),
		Slug: types.StringValue("notion-api"), DisplayName: types.StringValue("Notion API"),
		OwnerType: types.StringValue("profile"), OwnerID: types.StringValue(testSecretOwnerID),
		ValueWO: types.StringNull(), ValueWOVersion: types.Int64Value(1),
	}
}

// secretConnectionTestJSON is a connection response, with the owner's
// credential when credentialID is set.
func secretConnectionTestJSON(credentialID string) secretConnectionAPI {
	result := secretConnectionAPI{ID: testSecretConnectionID, Slug: "notion-api", DisplayName: "Notion API"}
	result.Credential.Kind = "secret"
	if credentialID != "" {
		result.Credential.CredentialID = credentialID
		result.Credential.OwnerType = "profile"
		result.Credential.OwnerID = testSecretOwnerID
	}
	return result
}

func TestSecretConnectionLifecycle(t *testing.T) {
	const secret = "synthetic-notion-token"
	for _, tc := range []struct {
		name, workspace, wantWorkspace string
	}{
		{name: "provider fallback", wantWorkspace: "provider-workspace"},
		{name: "workspace override", workspace: "resource-workspace", wantWorkspace: "resource-workspace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			var calls []string
			res := secretConnectionTestResource(t, func(w http.ResponseWriter, req *http.Request) {
				calls = append(calls, req.Method+" "+req.URL.Path)
				if got := req.Header.Get("X-Tenant-Id"); got != tc.wantWorkspace {
					t.Errorf("workspace = %q, want %q", got, tc.wantWorkspace)
				}
				switch req.Method + " " + req.URL.Path {
				case "POST /v1/agent-auth/connections":
					var payload struct {
						Slug        string            `json:"slug"`
						DisplayName string            `json:"display_name"`
						Credential  map[string]string `json:"credential"`
					}
					decodeJSON(t, req, &payload)
					want := map[string]string{"kind": "secret", "owner_type": "profile", "owner_id": testSecretOwnerID, "value": secret}
					if payload.Slug != "notion-api" || payload.DisplayName != "Notion API" || len(payload.Credential) != len(want) {
						t.Errorf("create payload = %+v", payload)
					}
					for key, value := range want {
						if payload.Credential[key] != value {
							t.Errorf("credential %s = %q, want %q", key, payload.Credential[key], value)
						}
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusCreated)
					writeJSON(t, w, secretConnectionTestJSON(""))
				case "GET /v1/agent-auth/connections/" + testSecretConnectionID:
					query := req.URL.Query()
					if query.Get("credential_owner_type") != "profile" || query.Get("credential_owner_id") != testSecretOwnerID {
						t.Errorf("read must filter by the credential owner: %v", query)
					}
					writeJSON(t, w, secretConnectionTestJSON(testSecretCredentialID))
				case "PATCH /v1/agent-auth/credentials/" + testSecretCredentialID:
					var payload map[string]string
					decodeJSON(t, req, &payload)
					if len(payload) != 1 || payload["secret"] != "rotated-token" {
						t.Errorf("credential PATCH = %v", payload)
					}
					writeJSON(t, w, map[string]any{})
				case "PATCH /v1/agent-auth/connections/" + testSecretConnectionID:
					var payload map[string]string
					decodeJSON(t, req, &payload)
					if len(payload) != 1 || payload["display_name"] != "Notion" {
						t.Errorf("connection PATCH = %v", payload)
					}
					result := secretConnectionTestJSON("")
					result.DisplayName = "Notion"
					writeJSON(t, w, result)
				case "DELETE /v1/agent-auth/credentials/" + testSecretCredentialID:
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
				}
			})

			plan := secretConnectionTestModel()
			if tc.workspace != "" {
				plan.WorkspaceID = types.StringValue(tc.workspace)
			}
			created, err := res.createSecretConnection(ctx, plan, secret)
			if err != nil {
				t.Fatal(err)
			}
			if created.ID.ValueString() != testSecretConnectionID || created.CredentialID.ValueString() != testSecretCredentialID || created.ValueWOVersion.ValueInt64() != 1 {
				t.Fatalf("created = %+v", created)
			}

			read, err := res.readSecretConnection(ctx, created)
			if err != nil || read.CredentialID.ValueString() != testSecretCredentialID {
				t.Fatalf("read = %+v, %v", read, err)
			}

			next := read
			next.DisplayName = types.StringValue("Notion")
			next.ValueWOVersion = types.Int64Value(2)
			updated, err := res.updateSecretConnection(ctx, next, read, "rotated-token")
			if err != nil || updated.DisplayName.ValueString() != "Notion" || updated.ValueWOVersion.ValueInt64() != 2 {
				t.Fatalf("updated = %+v, %v", updated, err)
			}

			// A rename alone leaves the secret alone.
			calls = nil
			renamed := updated
			renamed.DisplayName = types.StringValue("Notion")
			if _, err := res.updateSecretConnection(ctx, renamed, updated, ""); err != nil {
				t.Fatal(err)
			}
			if len(calls) != 0 {
				t.Errorf("an unchanged configuration must send nothing: %v", calls)
			}

			calls = nil
			var resp resource.DeleteResponse
			state := tfsdk.State{Schema: secretConnectionTestSchema()}
			if diags := state.Set(ctx, updated); diags.HasError() {
				t.Fatal(diags)
			}
			res.Delete(ctx, resource.DeleteRequest{State: state}, &resp)
			if resp.Diagnostics.HasError() {
				t.Fatal(resp.Diagnostics)
			}
			// Other owners may share the connection, so destroy keeps it.
			want := []string{"DELETE /v1/agent-auth/credentials/" + testSecretCredentialID}
			if strings.Join(calls, ",") != strings.Join(want, ",") {
				t.Errorf("delete calls = %v, want %v", calls, want)
			}
		})
	}
}

func TestSecretConnectionImportBySlugRecoversOwner(t *testing.T) {
	ctx := context.Background()
	res := secretConnectionTestResource(t, func(w http.ResponseWriter, req *http.Request) {
		if got := req.Header.Get("X-Tenant-Id"); got != "resource-workspace" {
			t.Errorf("workspace = %q", got)
		}
		switch req.Method + " " + req.URL.Path {
		case "GET /v1/agent-auth/connections":
			if req.URL.Query().Get("slug") != "notion-api" {
				t.Errorf("slug filter = %q", req.URL.Query().Get("slug"))
			}
			writeJSON(t, w, map[string]any{"items": []secretConnectionAPI{secretConnectionTestJSON("")}})
		case "GET /v1/agent-auth/credentials":
			query := req.URL.Query()
			if query.Get("connection_id") != testSecretConnectionID || query.Get("kind") != "secret" {
				t.Errorf("credential filters = %v", query)
			}
			writeJSON(t, w, map[string]any{"items": []secretCredentialAPI{{CredentialID: testSecretCredentialID, Kind: "secret", OwnerType: "profile", OwnerID: testSecretOwnerID}}})
		case "GET /v1/agent-auth/connections/" + testSecretConnectionID:
			writeJSON(t, w, secretConnectionTestJSON(testSecretCredentialID))
		default:
			t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})

	var importResp resource.ImportStateResponse
	importResp.State = tfsdk.State{Schema: secretConnectionTestSchema(), Raw: tftypes.NewValue(secretConnectionTestSchema().Type().TerraformType(ctx), nil)}
	res.ImportState(ctx, resource.ImportStateRequest{ID: "resource-workspace/notion-api"}, &importResp)
	if importResp.Diagnostics.HasError() {
		t.Fatal(importResp.Diagnostics)
	}
	var imported secretConnectionModel
	if diags := importResp.State.Get(ctx, &imported); diags.HasError() {
		t.Fatal(diags)
	}

	read, err := res.readSecretConnection(ctx, imported)
	if err != nil {
		t.Fatal(err)
	}
	if read.ID.ValueString() != testSecretConnectionID || read.OwnerType.ValueString() != "profile" || read.OwnerID.ValueString() != testSecretOwnerID || read.CredentialID.ValueString() != testSecretCredentialID {
		t.Fatalf("imported state = %+v", read)
	}
	if !read.ValueWOVersion.IsNull() {
		t.Error("an imported connection must have no value_wo_version, so the next apply writes the secret")
	}
}

// Joining a connection that already exists under another name renames it after
// the credential is created. A caller who may add credentials but not rename
// connections must not leave a credential that state does not hold: the next
// create would conflict with it.
func TestSecretConnectionDeniedRenameRemovesCredential(t *testing.T) {
	var calls []string
	res := secretConnectionTestResource(t, func(w http.ResponseWriter, req *http.Request) {
		calls = append(calls, req.Method+" "+req.URL.Path)
		existing := secretConnectionTestJSON("")
		existing.DisplayName = "Notion"
		switch req.Method + " " + req.URL.Path {
		case "POST /v1/agent-auth/connections":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			writeJSON(t, w, existing)
		case "GET /v1/agent-auth/connections/" + testSecretConnectionID:
			existing.Credential = secretConnectionTestJSON(testSecretCredentialID).Credential
			writeJSON(t, w, existing)
		case "PATCH /v1/agent-auth/connections/" + testSecretConnectionID:
			w.WriteHeader(http.StatusForbidden)
		case "DELETE /v1/agent-auth/credentials/" + testSecretCredentialID:
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	_, err := res.createSecretConnection(context.Background(), secretConnectionTestModel(), "token")
	var apiErr *langsmith.Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusForbidden {
		t.Fatalf("err = %v, want the denied rename", err)
	}
	if last := calls[len(calls)-1]; last != "DELETE /v1/agent-auth/credentials/"+testSecretCredentialID {
		t.Errorf("the created credential must be deleted: %v", calls)
	}
}

// A rejected create, as for a slug held by an OAuth connection, changes nothing.
func TestSecretConnectionRejectedCreateLeavesConnection(t *testing.T) {
	res := secretConnectionTestResource(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Method+" "+req.URL.Path != "POST /v1/agent-auth/connections" {
			t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
		}
		w.WriteHeader(http.StatusConflict)
	})
	if _, err := res.createSecretConnection(context.Background(), secretConnectionTestModel(), "token"); err == nil {
		t.Fatal("a rejected create must fail")
	}
}

func TestSecretConnectionImportNeedsOneSecretCredential(t *testing.T) {
	res := secretConnectionTestResource(t, func(w http.ResponseWriter, req *http.Request) {
		writeJSON(t, w, map[string]any{"items": []secretCredentialAPI{
			{CredentialID: "a", Kind: "secret", OwnerType: "profile", OwnerID: "one"},
			{CredentialID: "b", Kind: "secret", OwnerType: "user", OwnerID: "two"},
		}})
	})
	state := secretConnectionModel{ID: types.StringValue(testSecretConnectionID), WorkspaceID: types.StringNull(), OwnerType: types.StringNull(), OwnerID: types.StringNull()}
	if _, err := res.readSecretConnection(context.Background(), state); !errors.Is(err, errSecretConnectionOwnerUnknown) {
		t.Fatalf("err = %v, want %v", err, errSecretConnectionOwnerUnknown)
	}
}

func TestSecretConnectionReadNotFound(t *testing.T) {
	res := secretConnectionTestResource(t, func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	state := secretConnectionTestModel()
	state.ID = types.StringValue(testSecretConnectionID)
	if _, err := res.readSecretConnection(context.Background(), state); !isLangSmithNotFound(err) {
		t.Fatalf("err = %v, want not found", err)
	}
}

func TestSecretConnectionWithheldValue(t *testing.T) {
	ctx := context.Background()
	testSchema := secretConnectionTestSchema()
	config := tfsdk.Config{Schema: testSchema, Raw: tftypes.NewValue(testSchema.Type().TerraformType(ctx), map[string]tftypes.Value{
		"id": tftypes.NewValue(tftypes.String, nil), "credential_id": tftypes.NewValue(tftypes.String, nil),
		"workspace_id": tftypes.NewValue(tftypes.String, nil), "slug": tftypes.NewValue(tftypes.String, "notion-api"),
		"display_name": tftypes.NewValue(tftypes.String, "Notion API"), "owner_type": tftypes.NewValue(tftypes.String, "profile"),
		"owner_id": tftypes.NewValue(tftypes.String, testSecretOwnerID), "value_wo": tftypes.NewValue(tftypes.String, nil),
		"value_wo_version": tftypes.NewValue(tftypes.Number, 1),
	})}
	if _, err := secretValue(ctx, config); !errors.Is(err, errSecretWithheld) {
		t.Fatalf("err = %v, want %v", err, errSecretWithheld)
	}
}

func TestSecretConnectionErrorsHideResponseBodies(t *testing.T) {
	res := secretConnectionTestResource(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"detail":"synthetic-notion-token rejected"}`))
	})
	_, err := res.createSecretConnection(context.Background(), secretConnectionTestModel(), "synthetic-notion-token")
	message := secretConnectionError(err)
	if strings.Contains(message, "synthetic-notion-token") || !strings.Contains(message, "HTTP 409") {
		t.Fatalf("message = %q", message)
	}
}

func TestSecretConnectionImportIDs(t *testing.T) {
	ctx := context.Background()
	for _, id := range []string{"", "/", "a/", "/b", "a/b/c"} {
		var resp resource.ImportStateResponse
		resp.State = tfsdk.State{Schema: secretConnectionTestSchema(), Raw: tftypes.NewValue(secretConnectionTestSchema().Type().TerraformType(ctx), nil)}
		(&secretConnectionResource{}).ImportState(ctx, resource.ImportStateRequest{ID: id}, &resp)
		if !resp.Diagnostics.HasError() {
			t.Errorf("import ID %q must be rejected", id)
		}
	}
}

func secretConnectionTestSchema() schema.Schema {
	var response resource.SchemaResponse
	NewSecretConnectionResource().Schema(context.Background(), resource.SchemaRequest{}, &response)
	return response.Schema
}
