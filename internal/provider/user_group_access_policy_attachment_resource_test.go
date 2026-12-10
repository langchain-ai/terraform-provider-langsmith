package provider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func TestAccUserGroupAccessPolicyAttachmentOffline(t *testing.T) {
	if os.Getenv("TF_ACC") != "1" {
		t.Skip("set TF_ACC=1 to run the offline Terraform acceptance test")
	}

	const group = "10000000-0000-4000-8000-000000000001"
	const policy = "20000000-0000-4000-8000-000000000001"
	const workspace = "30000000-0000-4000-8000-000000000001"
	const groupPath = "/api/v1/platform/orgs/current/user-groups/" + group
	const policiesPath = groupPath + "/access-policies"
	const pageCursor = "next/+="

	var mu sync.Mutex
	attachments := map[string]bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case req.Method == http.MethodGet && req.URL.Path == groupPath:
			writeJSON(t, w, map[string]string{"id": group})
		case req.Method == http.MethodPost && req.URL.Path == policiesPath:
			var payload struct {
				PolicyID    string  `json:"access_policy_id"`
				WorkspaceID *string `json:"workspace_id"`
			}
			decodeJSON(t, req, &payload)
			if payload.PolicyID != policy || (payload.WorkspaceID != nil && *payload.WorkspaceID != workspace) {
				t.Errorf("unexpected attach payload: %+v", payload)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			scope := ""
			item := map[string]string{"id": policy}
			if payload.WorkspaceID != nil {
				scope = *payload.WorkspaceID
				item["workspace_id"] = scope
			}
			status := http.StatusCreated
			if attachments[scope] {
				status = http.StatusOK
			}
			attachments[scope] = true
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			writeJSON(t, w, item)
		case req.Method == http.MethodGet && req.URL.Path == policiesPath:
			items := []map[string]string{}
			var next *string
			switch req.URL.Query().Get("cursor") {
			case "":
				if attachments[workspace] {
					items = append(items, map[string]string{"id": policy, "workspace_id": workspace})
					cursor := pageCursor
					next = &cursor
				} else if attachments[""] {
					items = append(items, map[string]string{"id": policy})
				}
			case pageCursor:
				if attachments[""] {
					items = append(items, map[string]string{"id": policy})
				}
			default:
				t.Errorf("unexpected page query: %s", req.URL.RawQuery)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			writeJSON(t, w, map[string]any{"items": items, "next_cursor": next})
		case req.Method == http.MethodDelete && req.URL.Path == policiesPath+"/"+policy:
			delete(attachments, req.URL.Query().Get("workspace_id"))
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", req.Method, req.URL.RequestURI())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	all := fmt.Sprintf(`
provider "langsmith" {
  api_url      = %q
  api_key      = "offline-test-key"
  workspace_id = "40000000-0000-4000-8000-000000000001"
}
resource "langsmith_user_group_access_policy_attachment" "all" {
  user_group_id    = %q
  access_policy_id = %q
}
`, server.URL, group, policy)
	both := all + fmt.Sprintf(`
resource "langsmith_user_group_access_policy_attachment" "one" {
  user_group_id    = %q
  access_policy_id = %q
  workspace_id    = %q
}
`, group, policy, workspace)
	const allResource = "langsmith_user_group_access_policy_attachment.all"
	const oneResource = "langsmith_user_group_access_policy_attachment.one"
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
			"langsmith": providerserver.NewProtocol6WithError(New("test")()),
		},
		Steps: []resource.TestStep{
			{
				PreConfig:   func() { mu.Lock(); defer mu.Unlock(); attachments[""] = true },
				Config:      all,
				ExpectError: regexp.MustCompile(`policy is already attached in this scope`),
			},
			{
				PreConfig: func() {
					mu.Lock()
					defer mu.Unlock()
					if !attachments[""] {
						t.Error("duplicate create removed the original attachment")
					}
					delete(attachments, "")
				},
				Config: both,
			},
			{
				Config: both,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(allResource, "workspace_id"),
					resource.TestCheckResourceAttr(oneResource, "workspace_id", workspace),
				),
			},
			{ResourceName: allResource, ImportState: true, ImportStateId: group + "/" + policy, ImportStateVerify: true},
			{ResourceName: oneResource, ImportState: true, ImportStateId: group + "/" + policy + "/" + workspace, ImportStateVerify: true},
			{
				PreConfig: func() {
					mu.Lock()
					defer mu.Unlock()
					delete(attachments, "")
				},
				Config: both,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(allResource, plancheck.ResourceActionCreate),
						plancheck.ExpectResourceAction(oneResource, plancheck.ResourceActionNoop),
					},
				},
			},
			{
				Config: all,
				Check: func(*terraform.State) error {
					mu.Lock()
					defer mu.Unlock()
					if !attachments[""] || attachments[workspace] {
						return fmt.Errorf("detaching the workspace policy changed the wrong scope: %v", attachments)
					}
					return nil
				},
			},
		},
		CheckDestroy: func(*terraform.State) error {
			mu.Lock()
			defer mu.Unlock()
			if len(attachments) != 0 {
				return fmt.Errorf("attachments remain after destroy: %v", attachments)
			}
			return nil
		},
	})
}
