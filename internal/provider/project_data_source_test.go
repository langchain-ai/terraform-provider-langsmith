package provider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/langchain-ai/langsmith-go"
	"github.com/langchain-ai/langsmith-go/option"
)

func TestProjectDataSourceRead(t *testing.T) {
	const match = `{"id":"405fb813-9947-4a82-aef1-39e689e05f47","name":"example","description":"Tracing project"}`
	for _, tc := range []struct {
		name          string
		first, second string
		wantError     string
		legacy        bool
	}{
		{name: "match after empty page", second: match},
		{name: "agent tracing project", second: `{"type":"AGENT",` + match[1:]},
		{name: "legacy server", legacy: true},
		{name: "not found", second: `{"name":"example-other"}`, wantError: "LangSmith Project Not Found"},
		{name: "duplicate across pages", first: match, second: `{"id":"9a5839eb-b584-4d1a-86fc-9c6c2dc2df05","name":"example"}`, wantError: "Multiple LangSmith Projects Found"},
		{name: "later page fails", first: match, wantError: "Unable to List LangSmith Projects"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				query := r.URL.Query()
				if tc.legacy && r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions" && query.Get("name") == "example" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, "[%s]", match)
					return
				}
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/sessions" || !slices.Equal(query["type"], []string{"PROJECT", "AGENT"}) || query.Get("name") != "example" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.RequestURI())
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if tc.legacy {
					http.NotFound(w, r)
					return
				}
				switch query.Get("cursor") {
				case "":
					_, _ = fmt.Fprintf(w, `{"items":[%s],"next_cursor":"next"}`, tc.first)
				case "next":
					if tc.second == "" {
						http.Error(w, "missing cursor", http.StatusNotFound)
						return
					}
					_, _ = fmt.Fprintf(w, `{"items":[%s],"next_cursor":null}`, tc.second)
				default:
					t.Errorf("unexpected cursor: %q", query.Get("cursor"))
					http.Error(w, "unexpected cursor", http.StatusBadRequest)
				}
			}))
			defer server.Close()

			ctx := t.Context()
			source := &ProjectDataSource{client: langsmith.NewClient(option.WithBaseURL(server.URL), option.WithAPIKey("test-key"))}
			var schema datasource.SchemaResponse
			source.Schema(ctx, datasource.SchemaRequest{}, &schema)
			state := tfsdk.State{Schema: schema.Schema}
			if diags := state.Set(ctx, projectDataSourceModel{Name: types.StringValue("example")}); diags.HasError() {
				t.Fatalf("set config: %v", diags)
			}
			resp := datasource.ReadResponse{State: tfsdk.State{Schema: schema.Schema}}
			source.Read(ctx, datasource.ReadRequest{Config: tfsdk.Config(state)}, &resp)
			if tc.wantError != "" {
				if len(resp.Diagnostics) != 1 || resp.Diagnostics[0].Summary() != tc.wantError {
					t.Fatalf("diagnostics = %v, want %q", resp.Diagnostics, tc.wantError)
				}
				return
			}
			if resp.Diagnostics.HasError() {
				t.Fatalf("read: %v", resp.Diagnostics)
			}
			var got projectDataSourceModel
			if diags := resp.State.Get(ctx, &got); diags.HasError() {
				t.Fatalf("get state: %v", diags)
			}
			if got.ID.ValueString() != "405fb813-9947-4a82-aef1-39e689e05f47" || got.Description.ValueString() != "Tracing project" {
				t.Fatalf("project state = %#v", got)
			}
		})
	}
}
