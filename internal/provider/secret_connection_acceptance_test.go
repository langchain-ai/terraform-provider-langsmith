package provider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// secretConnectionFixture is an in-memory Agent Auth connections API.
type secretConnectionFixture struct {
	t           *testing.T
	mu          sync.Mutex
	connections map[string]secretConnectionAPI // by ID
	credentials map[string]secretConnectionFixtureCredential
}

type secretConnectionFixtureCredential struct {
	connectionID, ownerType, ownerID, secret string
}

func newSecretConnectionFixture(t *testing.T) *secretConnectionFixture {
	return &secretConnectionFixture{t: t, connections: map[string]secretConnectionAPI{}, credentials: map[string]secretConnectionFixtureCredential{}}
}

// ownerCredential returns the ID and secret of the owner's credential.
func (f *secretConnectionFixture) ownerCredential(ownerID string) (string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, credential := range f.credentials {
		if credential.ownerID == ownerID {
			return id, credential.secret
		}
	}
	return "", ""
}

func (f *secretConnectionFixture) deleteCredentials() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.credentials = map[string]secretConnectionFixtureCredential{}
}

// view is a connection with the owner's credential, as the API returns it.
func (f *secretConnectionFixture) view(connection secretConnectionAPI, ownerType, ownerID string) secretConnectionAPI {
	connection.Credential.Kind = "secret"
	for id, credential := range f.credentials {
		if credential.connectionID == connection.ID && credential.ownerType == ownerType && credential.ownerID == ownerID {
			connection.Credential.CredentialID, connection.Credential.OwnerType, connection.Credential.OwnerID = id, ownerType, ownerID
		}
	}
	return connection
}

func (f *secretConnectionFixture) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.t
	w.Header().Set("Content-Type", "application/json")
	connectionID, isConnection := strings.CutPrefix(req.URL.Path, "/v1/agent-auth/connections/")
	credentialID, isCredential := strings.CutPrefix(req.URL.Path, "/v1/agent-auth/credentials/")
	switch {
	case req.Method == http.MethodPost && req.URL.Path == "/v1/agent-auth/connections":
		var payload struct {
			Slug        string            `json:"slug"`
			DisplayName string            `json:"display_name"`
			Credential  map[string]string `json:"credential"`
		}
		decodeJSON(t, req, &payload)
		var connection secretConnectionAPI
		for _, existing := range f.connections {
			if existing.Slug == payload.Slug {
				connection = existing
			}
		}
		if connection.ID == "" {
			connection = secretConnectionAPI{ID: uuid.NewString(), Slug: payload.Slug, DisplayName: payload.DisplayName}
			f.connections[connection.ID] = connection
		}
		ownerType, ownerID := payload.Credential["owner_type"], payload.Credential["owner_id"]
		if f.view(connection, ownerType, ownerID).Credential.CredentialID != "" {
			w.WriteHeader(http.StatusConflict)
			return
		}
		f.credentials[uuid.NewString()] = secretConnectionFixtureCredential{connection.ID, ownerType, ownerID, payload.Credential["value"]}
		w.WriteHeader(http.StatusCreated)
		connection.Credential.Kind = "secret"
		writeJSON(t, w, connection)
	case isConnection && req.Method == http.MethodGet:
		connection, ok := f.connections[connectionID]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		query := req.URL.Query()
		writeJSON(t, w, f.view(connection, query.Get("credential_owner_type"), query.Get("credential_owner_id")))
	case isConnection && req.Method == http.MethodPatch:
		connection, ok := f.connections[connectionID]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var payload map[string]string
		decodeJSON(t, req, &payload)
		connection.DisplayName = payload["display_name"]
		f.connections[connectionID] = connection
		writeJSON(t, w, f.view(connection, "", ""))
	case isCredential && req.Method == http.MethodPatch:
		credential, ok := f.credentials[credentialID]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var payload map[string]string
		decodeJSON(t, req, &payload)
		credential.secret = payload["secret"]
		f.credentials[credentialID] = credential
		writeJSON(t, w, map[string]any{})
	case isCredential && req.Method == http.MethodDelete:
		if _, ok := f.credentials[credentialID]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		delete(f.credentials, credentialID)
		w.WriteHeader(http.StatusNoContent)
	default:
		t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}
}

// TF_ACC=1 runs real Terraform against the fixture, including recovery from a
// credential deleted outside Terraform.
func TestAccSecretConnection(t *testing.T) {
	if os.Getenv("TF_ACC") != "1" {
		t.Skip("set TF_ACC=1 to run Terraform acceptance")
	}
	fixture := newSecretConnectionFixture(t)
	server := httptest.NewServer(fixture)
	t.Cleanup(server.Close)
	providerConfig := fmt.Sprintf(`
provider "langsmith" {
  api_url = %q
  api_key = "test-service-key"
}
`, server.URL)
	config := func(displayName, secret string, version int) string {
		return providerConfig + fmt.Sprintf(`
resource "langsmith_secret_connection" "test" {
  slug             = "notion-api"
  display_name     = %q
  owner_type       = "profile"
  owner_id         = %q
  value_wo         = %q
  value_wo_version = %d
}
`, displayName, testSecretOwnerID, secret, version)
	}
	expectConnectionNamed := func(displayName string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if len(fixture.connections) != 1 {
				return fmt.Errorf("connections = %d, want 1", len(fixture.connections))
			}
			for _, connection := range fixture.connections {
				if connection.DisplayName != displayName {
					return fmt.Errorf("connection name = %q, want %q", connection.DisplayName, displayName)
				}
			}
			return nil
		}
	}
	address := "langsmith_secret_connection.test"
	// expectCredential checks the owner's credential holds secret, and that
	// state names it.
	expectCredential := func(secret string, check func(id string) error) resource.TestCheckFunc {
		return func(state *terraform.State) error {
			id, got := fixture.ownerCredential(testSecretOwnerID)
			if id == "" || got != secret {
				return fmt.Errorf("owner's credential does not hold the configured secret")
			}
			if stateID := state.RootModule().Resources[address].Primary.Attributes["credential_id"]; stateID != id {
				return fmt.Errorf("credential_id = %q, want %q", stateID, id)
			}
			return check(id)
		}
	}
	firstCredential := ""
	recreatedCredential := ""
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
			"langsmith": providerserver.NewProtocol6WithError(New("test")()),
		},
		CheckDestroy: func(*terraform.State) error {
			if id, _ := fixture.ownerCredential(testSecretOwnerID); id != "" {
				return fmt.Errorf("destroy kept the owner's credential")
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if len(fixture.connections) != 1 {
				return fmt.Errorf("destroy must keep the connection, which other owners may share")
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: config("Notion API", "token-1", 1),
				Check: expectCredential("token-1", func(id string) error {
					firstCredential = id
					return nil
				}),
			},
			{
				PreConfig: fixture.deleteCredentials,
				Config:    config("Notion API", "token-1", 1),
				Check: expectCredential("token-1", func(id string) error {
					if id == firstCredential {
						return fmt.Errorf("apply must create a new credential")
					}
					recreatedCredential = id
					return nil
				}),
			},
			{
				Config: config("Notion", "token-2", 2),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(address, "display_name", "Notion"),
					expectCredential("token-2", func(id string) error {
						if id != recreatedCredential {
							return fmt.Errorf("rotating the secret must keep the credential")
						}
						return nil
					}),
				),
			},
			// Destroy keeps the connection; a new resource with the slug reuses
			// it under its own display name.
			{Config: providerConfig, Check: expectConnectionNamed("Notion")},
			{
				Config: config("Notion REST", "token-3", 1),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(address, "display_name", "Notion REST"),
					expectConnectionNamed("Notion REST"),
					expectCredential("token-3", func(string) error { return nil }),
				),
			},
		},
	})
}
