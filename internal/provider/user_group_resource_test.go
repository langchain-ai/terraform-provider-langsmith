package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func TestUserGroupUpdatePayloadClearsIdpGroupWithNull(t *testing.T) {
	payload := userGroupUpdatePayloadFromModel(userGroupResourceModel{
		Name:           types.StringValue("Support"),
		Description:    types.StringValue(""),
		IdpGroupName:   types.StringNull(),
		IdpSyncEnabled: types.BoolValue(false),
	})
	got, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"name":"Support","description":"","idp_group_name":null,"idp_sync_enabled":false}`
	if string(got) != want {
		t.Fatalf("payload = %s, want %s", got, want)
	}
}

func TestUserGroupPathsUsePublicPrefix(t *testing.T) {
	for _, p := range []string{userGroupsPath, userGroupPath("g"), userGroupWorkspaceGrantsPath("g"), userGroupWorkspaceGrantPath("g", "w")} {
		if !strings.HasPrefix(p, "api/v1/platform/orgs/current/user-groups") {
			t.Errorf("path %q has the wrong prefix", p)
		}
	}
}

func TestAccUserGroupResourcesOffline(t *testing.T) {
	if os.Getenv("TF_ACC") != "1" {
		t.Skip("set TF_ACC=1 to run the offline Terraform acceptance test")
	}

	backend := newUserGroupBackend()
	server := httptest.NewServer(backend)
	t.Cleanup(server.Close)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
			"langsmith": providerserver.NewProtocol6WithError(New("test")()),
		},
		Steps: []resource.TestStep{
			{
				Config:      userGroupConfig(server.URL, `idp_sync_enabled = true`, "40000000-0000-4000-8000-000000000001"),
				ExpectError: regexp.MustCompile(`idp_sync_enabled can be true only when idp_group_name is set`),
			},
			{
				Config:      userGroupConfig(server.URL, `idp_group_name = " okta-support "`, "40000000-0000-4000-8000-000000000001"),
				ExpectError: regexp.MustCompile(`cannot have leading or trailing`),
			},
			{
				Config:      userGroupConfig(server.URL, fmt.Sprintf("idp_group_name = %q", strings.Repeat("é", 256)), "40000000-0000-4000-8000-000000000001"),
				ExpectError: regexp.MustCompile(`1–255 characters`),
			},
			{
				Config: userGroupConfig(server.URL, `idp_group_name = "okta-support"
  idp_sync_enabled = true`, "40000000-0000-4000-8000-000000000001"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("langsmith_user_group.test", "id", "10000000-0000-4000-8000-000000000001"),
					resource.TestCheckResourceAttr("langsmith_user_group.test", "organization_id", "org-1"),
					resource.TestCheckResourceAttr("langsmith_user_group.test", "description", ""),
					resource.TestCheckResourceAttr("langsmith_user_group.test", "idp_group_name", "okta-support"),
					resource.TestCheckResourceAttr("langsmith_user_group.test", "idp_sync_enabled", "true"),
					resource.TestCheckResourceAttr("langsmith_user_group_workspace_grant.test", "id", "10000000-0000-4000-8000-000000000001/30000000-0000-4000-8000-000000000001"),
					resource.TestCheckResourceAttr("langsmith_user_group_workspace_grant.test", "role_id", "40000000-0000-4000-8000-000000000001"),
					resource.TestCheckResourceAttr("langsmith_user_group_workspace_grant.test", "role_name", "Viewer"),
				),
			},
			{
				ResourceName:      "langsmith_user_group.test",
				ImportState:       true,
				ImportStateId:     "10000000-0000-4000-8000-000000000001",
				ImportStateVerify: true,
			},
			{
				ResourceName:      "langsmith_user_group_workspace_grant.test",
				ImportState:       true,
				ImportStateId:     "10000000-0000-4000-8000-000000000001/30000000-0000-4000-8000-000000000001",
				ImportStateVerify: true,
			},
			{
				Config: userGroupConfig(server.URL, ``, "40000000-0000-4000-8000-000000000002"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("langsmith_user_group.test", plancheck.ResourceActionUpdate),
						plancheck.ExpectResourceAction("langsmith_user_group_workspace_grant.test", plancheck.ResourceActionUpdate),
						plancheck.ExpectResourceAction("langsmith_user_group_access_policy_attachment.test", plancheck.ResourceActionNoop),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("langsmith_user_group.test", "idp_group_name"),
					resource.TestCheckResourceAttr("langsmith_user_group.test", "idp_sync_enabled", "false"),
					resource.TestCheckResourceAttr("langsmith_user_group_workspace_grant.test", "role_id", "40000000-0000-4000-8000-000000000002"),
					resource.TestCheckResourceAttr("langsmith_user_group_workspace_grant.test", "role_name", "Editor"),
				),
			},
			{
				Config: userGroupConfig(server.URL, ``, "40000000-0000-4000-8000-000000000002"),
				Taint:  []string{"langsmith_user_group_workspace_grant.test"},
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("langsmith_user_group_access_policy_attachment.test", plancheck.ResourceActionDestroyBeforeCreate),
				}},
			},
			{
				PreConfig: func() {
					backend.deleteGrant("10000000-0000-4000-8000-000000000001", "30000000-0000-4000-8000-000000000001")
				},
				Config: userGroupConfig(server.URL, ``, "40000000-0000-4000-8000-000000000002"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("langsmith_user_group_workspace_grant.test", plancheck.ResourceActionCreate),
					},
				},
			},
			{
				Config:   userGroupConfig(server.URL, ``, "40000000-0000-4000-8000-000000000002"),
				PlanOnly: true,
			},
		},
		CheckDestroy: func(*terraform.State) error {
			if backend.count() != 0 {
				return fmt.Errorf("user groups remain after destroy")
			}
			return nil
		},
	})
}

func userGroupConfig(apiURL, idp, roleID string) string {
	return fmt.Sprintf(`
provider "langsmith" {
  api_url = %q
  api_key = "offline-test-key"
}

resource "langsmith_user_group" "test" {
  name = "Support"
  %s
}

resource "langsmith_user_group_workspace_grant" "test" {
  user_group_id = langsmith_user_group.test.id
  workspace_id  = "30000000-0000-4000-8000-000000000001"
  role_id       = %q
}

resource "langsmith_user_group_access_policy_attachment" "test" {
  user_group_id = langsmith_user_group.test.id
  workspace_id = langsmith_user_group_workspace_grant.test.workspace_id
  access_policy_id = "20000000-0000-4000-8000-000000000001"
  lifecycle {
    replace_triggered_by = [langsmith_user_group_workspace_grant.test.created_at]
  }
}
`, apiURL, idp, roleID)
}

type userGroupBackend struct {
	mu         sync.Mutex
	groups     map[string]*userGroupAPI
	grants     map[string]map[string]string
	generation int64
	createdAt  string
	attached   bool
	next       int
}

var userGroupTestRoleNames = map[string]string{"40000000-0000-4000-8000-000000000001": "Viewer", "40000000-0000-4000-8000-000000000002": "Editor"}

func newUserGroupBackend() *userGroupBackend {
	return &userGroupBackend{groups: map[string]*userGroupAPI{}, grants: map[string]map[string]string{}}
}

func (b *userGroupBackend) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.groups)
}

func (b *userGroupBackend) deleteGrant(groupID, workspaceID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.grants[groupID], workspaceID)
	b.attached = false
}

func (b *userGroupBackend) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	rest, ok := strings.CutPrefix(req.URL.Path, "/"+userGroupsPath)
	if !ok {
		http.Error(w, "unexpected path "+req.URL.Path, http.StatusNotFound)
		return
	}
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	switch {
	case rest == "" && req.Method == http.MethodPost:
		var payload map[string]any
		_ = json.NewDecoder(req.Body).Decode(&payload)
		if _, hasIdp := payload["idp_group_name"]; hasIdp {
			http.Error(w, "create does not accept idp_group_name", http.StatusBadRequest)
			return
		}
		b.next++
		name, _ := payload["name"].(string)
		description, _ := payload["description"].(string)
		group := &userGroupAPI{ID: fmt.Sprintf("10000000-0000-4000-8000-%012d", b.next), OrganizationID: "org-1", Name: name, Description: description}
		b.groups[group.ID] = group
		b.grants[group.ID] = map[string]string{}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(group)
	case len(parts) == 1:
		group := b.groups[parts[0]]
		if group == nil {
			http.Error(w, "user group not found", http.StatusNotFound)
			return
		}
		switch req.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(group)
		case http.MethodPatch:
			var payload userGroupUpdatePayload
			_ = json.NewDecoder(req.Body).Decode(&payload)
			if payload.IdpSyncEnabled && payload.IdpGroupName == nil {
				http.Error(w, "idp_sync_enabled needs an idp_group_name", http.StatusBadRequest)
				return
			}
			group.Name, group.Description, group.IdpGroupName, group.IdpSyncEnabled = payload.Name, payload.Description, payload.IdpGroupName, payload.IdpSyncEnabled
			_ = json.NewEncoder(w).Encode(group)
		case http.MethodDelete:
			delete(b.groups, parts[0])
			delete(b.grants, parts[0])
			w.WriteHeader(http.StatusNoContent)
		}
	case len(parts) >= 2 && parts[1] == "workspaces":
		grants, ok := b.grants[parts[0]]
		if !ok {
			http.Error(w, "user group not found", http.StatusNotFound)
			return
		}
		if len(parts) == 2 && req.Method == http.MethodPost {
			var payload userGroupWorkspaceGrantCreatePayload
			_ = json.NewDecoder(req.Body).Decode(&payload)
			if _, exists := grants[payload.WorkspaceID]; exists {
				http.Error(w, "already granted", http.StatusConflict)
				return
			}
			grants[payload.WorkspaceID] = payload.RoleID
			b.generation++
			b.createdAt = time.Unix(b.generation, 0).UTC().Format(time.RFC3339)
			w.WriteHeader(http.StatusCreated)
			b.writeGrant(w, payload.WorkspaceID, payload.RoleID)
			return
		}
		workspaceID := parts[2]
		roleID, exists := grants[workspaceID]
		if !exists {
			http.Error(w, "no access", http.StatusNotFound)
			return
		}
		switch req.Method {
		case http.MethodGet:
			b.writeGrant(w, workspaceID, roleID)
		case http.MethodPatch:
			var payload userGroupWorkspaceGrantUpdatePayload
			_ = json.NewDecoder(req.Body).Decode(&payload)
			grants[workspaceID] = payload.RoleID
			b.writeGrant(w, workspaceID, payload.RoleID)
		case http.MethodDelete:
			delete(grants, workspaceID)
			b.attached = false
			w.WriteHeader(http.StatusNoContent)
		}
	case len(parts) >= 2 && parts[1] == "access-policies":
		switch req.Method {
		case http.MethodGet:
			items := []map[string]string{}
			if b.attached {
				items = append(items, map[string]string{"id": "20000000-0000-4000-8000-000000000001", "workspace_id": "30000000-0000-4000-8000-000000000001"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		case http.MethodPost:
			var payload userGroupAccessPolicyAttachmentPayload
			_ = json.NewDecoder(req.Body).Decode(&payload)
			if payload.WorkspaceID == nil || b.grants[parts[0]][*payload.WorkspaceID] == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if b.attached {
				w.WriteHeader(http.StatusOK)
				return
			}
			b.attached = true
			w.WriteHeader(http.StatusCreated)
		case http.MethodDelete:
			b.attached = false
			w.WriteHeader(http.StatusNoContent)
		}

	default:
		http.Error(w, "unexpected request", http.StatusNotFound)
	}
}

func (b *userGroupBackend) writeGrant(w http.ResponseWriter, workspaceID, roleID string) {
	_ = json.NewEncoder(w).Encode(map[string]string{"workspace_id": workspaceID, "role_id": roleID, "role_name": userGroupTestRoleNames[roleID], "created_at": b.createdAt})
}
