package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const (
	modelPriceTestWorkspace = "offline-workspace"
	modelPriceTestOrg       = "offline-org"
	modelPriceTestBuiltinID = "builtin-gpt-4o"
)

// modelPriceBackend imitates the model-price-map API, including how it spells
// values back: costs as JSON floats and start_time in UTC.
type modelPriceBackend struct {
	t       *testing.T
	mu      sync.Mutex
	nextID  int
	entries map[string]*modelPriceBackendEntry
}

type modelPriceBackendEntry struct {
	tenant  string
	org     string
	builtin bool
	body    map[string]any
}

func newModelPriceBackend(t *testing.T) *modelPriceBackend {
	return &modelPriceBackend{t: t, entries: map[string]*modelPriceBackendEntry{
		modelPriceTestBuiltinID: {builtin: true, body: map[string]any{"name": "gpt-4o", "match_pattern": "^gpt-4o$", "prompt_cost": "0.0000025", "completion_cost": "0.00001"}},
	}}
}

func (b *modelPriceBackend) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	tenant := req.Header.Get("X-Tenant-Id")
	org := ""
	var id string
	switch {
	case strings.HasPrefix(req.URL.Path, "/api/v1/orgs/current/model-price-map"):
		org = modelPriceTestOrg
		id = strings.TrimPrefix(strings.TrimPrefix(req.URL.Path, "/api/v1/orgs/current/model-price-map"), "/")
	case strings.HasPrefix(req.URL.Path, "/api/v1/model-price-map"):
		id = strings.TrimPrefix(strings.TrimPrefix(req.URL.Path, "/api/v1/model-price-map"), "/")
	default:
		b.t.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	owns := func(entry *modelPriceBackendEntry) bool {
		if org != "" {
			return entry.org == org
		}
		return !entry.builtin && entry.org == "" && entry.tenant == tenant
	}

	switch {
	case req.Method == http.MethodPost && id == "":
		b.nextID++
		id = fmt.Sprintf("price-%d", b.nextID)
		entry := &modelPriceBackendEntry{org: org, body: b.decode(req)}
		if org == "" {
			entry.tenant = tenant
		}
		b.entries[id] = entry
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(b.response(id, entry))
	case req.Method == http.MethodGet && id != "":
		// The workspace route also returns the organization and default
		// prices the workspace inherits.
		entry, ok := b.entries[id]
		inherited := ok && org == "" && (entry.builtin || entry.org != "")
		if !ok || (!owns(entry) && !inherited) {
			http.Error(w, "Model price map not found", http.StatusNotFound)
			return
		}
		writeJSON(b.t, w, b.response(id, entry))
	case req.Method == http.MethodPut && id != "":
		entry, ok := b.entries[id]
		if !ok || !owns(entry) {
			http.Error(w, "Model price map not found", http.StatusNotFound)
			return
		}
		entry.body = b.decode(req)
		writeJSON(b.t, w, b.response(id, entry))
	case req.Method == http.MethodDelete && id != "":
		if entry, ok := b.entries[id]; ok && owns(entry) {
			delete(b.entries, id)
		}
		if org != "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(b.t, w, map[string]string{"message": "Model price map deleted successfully"})
	default:
		b.t.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (b *modelPriceBackend) decode(req *http.Request) map[string]any {
	var body map[string]any
	decodeJSON(b.t, req, &body)
	if body["match_path"] == nil {
		body["match_path"] = []any{"model", "model_name", "model_id", "model_path", "endpoint_name"}
	}
	return body
}

func (b *modelPriceBackend) response(id string, entry *modelPriceBackendEntry) map[string]any {
	result := map[string]any{"id": id, "tenant_id": nil, "organization_id": nil, "scope": "WORKSPACE"}
	for key, value := range entry.body {
		result[key] = value
	}
	switch {
	case entry.builtin:
		result["scope"] = "BUILTIN"
	case entry.org != "":
		result["organization_id"] = entry.org
		result["scope"] = "ORGANIZATION"
	default:
		result["tenant_id"] = entry.tenant
	}
	for _, key := range []string{"prompt_cost", "completion_cost"} {
		result[key] = b.float(key, entry.body[key])
	}
	for _, key := range []string{"prompt_cost_details", "completion_cost_details"} {
		details, ok := entry.body[key].(map[string]any)
		if !ok {
			continue
		}
		floats := map[string]any{}
		for name, value := range details {
			floats[name] = b.float(key+"."+name, value)
		}
		result[key] = floats
	}
	if start, ok := entry.body["start_time"].(string); ok {
		parsed, err := time.Parse(time.RFC3339Nano, start)
		if err != nil {
			b.t.Errorf("start_time %q: %v", start, err)
		}
		result["start_time"] = parsed.UTC().Format("2006-01-02T15:04:05.999999-07:00")
	}
	return result
}

func (b *modelPriceBackend) float(name string, value any) float64 {
	text, ok := value.(string)
	if !ok {
		b.t.Errorf("%s was sent as %T, want a decimal string", name, value)
		return 0
	}
	number, err := strconv.ParseFloat(text, 64)
	if err != nil {
		b.t.Errorf("%s = %q: %v", name, text, err)
	}
	return number
}

// tenantOf returns the workspace that owns the price with the given ID.
func (b *modelPriceBackend) tenantOf(id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if entry, ok := b.entries[id]; ok {
		return entry.tenant
	}
	return ""
}

func (b *modelPriceBackend) managedCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	count := 0
	for _, entry := range b.entries {
		if !entry.builtin {
			count++
		}
	}
	return count
}

func modelPriceAcceptanceConfig(apiURL, phase string) string {
	workspacePrice := `
  prompt_cost     = 0.0000025
  completion_cost = 0.00001
  prompt_cost_details = {
    cache_read = 0.00000025
  }`
	orgScope := "organization"
	otherWorkspacePrice := `
  prompt_cost     = 0.0000025
  completion_cost = 0.00001`
	if phase == "updated" {
		otherWorkspacePrice = `
  prompt_cost     = 0.15 / 1000000
  completion_cost = 0.00001
  prompt_cost_details = {
    cache_read = 0.15 / 1000000
  }`
		workspacePrice = `
  prompt_cost     = 0.000003
  completion_cost = 0`
	}
	if phase == "rescoped" {
		workspacePrice = `
  prompt_cost     = 0.000003
  completion_cost = 0`
		orgScope = "workspace"
	}
	return fmt.Sprintf(`
provider "langsmith" {
  api_url      = %[1]q
  api_key      = "offline-test-key"
  workspace_id = %[2]q
}

resource "langsmith_model_price" "workspace" {
  name           = "gpt-4o (negotiated)"
  match_pattern  = "^gpt-4o$"
  model_provider = "openai"%[3]s
}

resource "langsmith_model_price" "other_workspace" {
  workspace_id    = "other-workspace"
  name            = "gpt-4o (negotiated)"
  match_pattern   = "^gpt-4o$"%[5]s
}

resource "langsmith_model_price" "organization" {
  scope               = %[4]q
  name                = "claude-sonnet long context"
  match_pattern       = "^claude-sonnet"
  match_path          = ["model"]
  start_time          = "2026-01-01T00:00:00.25-05:00"
  prompt_tokens_above = 200000
  prompt_cost         = 0.000006
  completion_cost     = 0.0000225
}
`, apiURL, modelPriceTestWorkspace, workspacePrice, orgScope, otherWorkspacePrice)
}

func TestAccModelPriceOffline(t *testing.T) {
	if os.Getenv("TF_ACC") != "1" {
		t.Skip("set TF_ACC=1 to run the offline Terraform acceptance test")
	}
	backend := newModelPriceBackend(t)
	server := httptest.NewServer(backend)
	t.Cleanup(server.Close)

	var organizationID string
	checkCalculatedCost := func(value string) error {
		if cost, err := strconv.ParseFloat(value, 64); err != nil || cost != 0.15/1000000 {
			return fmt.Errorf("cost = %s, want 0.15 / 1000000", value)
		}
		return nil
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
			"langsmith": providerserver.NewProtocol6WithError(New("test")()),
		},
		CheckDestroy: func(*terraform.State) error {
			if n := backend.managedCount(); n != 0 {
				return fmt.Errorf("%d model prices left after destroy", n)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: modelPriceAcceptanceConfig(server.URL, "created"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("langsmith_model_price.workspace", "scope", "workspace"),
					resource.TestCheckResourceAttr("langsmith_model_price.workspace", "match_path.#", "5"),
					resource.TestCheckResourceAttr("langsmith_model_price.workspace", "prompt_cost", "0.0000025"),
					resource.TestCheckResourceAttr("langsmith_model_price.workspace", "prompt_cost_details.cache_read", "0.00000025"),
					resource.TestCheckResourceAttr("langsmith_model_price.organization", "organization_id", modelPriceTestOrg),
					resource.TestCheckResourceAttr("langsmith_model_price.organization", "start_time", "2026-01-01T00:00:00.25-05:00"),
					func(s *terraform.State) error {
						organizationID = s.RootModule().Resources["langsmith_model_price.organization"].Primary.ID
						return nil
					},
					modelPriceCheckTenant(backend, "langsmith_model_price.workspace", modelPriceTestWorkspace),
					modelPriceCheckTenant(backend, "langsmith_model_price.other_workspace", "other-workspace"),
				),
			},
			{
				ResourceName:      "langsmith_model_price.workspace",
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				ResourceName:      "langsmith_model_price.other_workspace",
				ImportState:       true,
				ImportStateIdFunc: modelPriceImportID("langsmith_model_price.other_workspace", "other-workspace"),
				ImportStateVerify: true,
			},
			{
				// Found through a workspace, but owned by the organization.
				ResourceName:            "langsmith_model_price.organization",
				ImportState:             true,
				ImportStateIdFunc:       modelPriceImportID("langsmith_model_price.organization", "other-workspace"),
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"start_time"},
			},
			{
				ResourceName:  "langsmith_model_price.workspace",
				ImportState:   true,
				ImportStateId: modelPriceTestBuiltinID,
				ExpectError:   regexp.MustCompile(`default prices cannot be managed`),
			},
			{
				Config: modelPriceAcceptanceConfig(server.URL, "updated"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("langsmith_model_price.workspace", plancheck.ResourceActionUpdate),
						plancheck.ExpectResourceAction("langsmith_model_price.organization", plancheck.ResourceActionNoop),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("langsmith_model_price.workspace", "completion_cost", "0"),
					resource.TestCheckNoResourceAttr("langsmith_model_price.workspace", "prompt_cost_details.%"),
					resource.TestCheckResourceAttrWith("langsmith_model_price.other_workspace", "prompt_cost", checkCalculatedCost),
					resource.TestCheckResourceAttrWith("langsmith_model_price.other_workspace", "prompt_cost_details.cache_read", checkCalculatedCost),
					modelPriceCheckTenant(backend, "langsmith_model_price.other_workspace", "other-workspace"),
				),
			},
			{
				Config: modelPriceAcceptanceConfig(server.URL, "rescoped"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("langsmith_model_price.organization", plancheck.ResourceActionDestroyBeforeCreate),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("langsmith_model_price.organization", "organization_id"),
					modelPriceCheckTenant(backend, "langsmith_model_price.organization", modelPriceTestWorkspace),
					func(s *terraform.State) error {
						if s.RootModule().Resources["langsmith_model_price.organization"].Primary.ID == organizationID {
							return fmt.Errorf("changing scope did not replace the price")
						}
						return nil
					},
				),
			},
		},
	})
}

func modelPriceCheckTenant(backend *modelPriceBackend, name, tenant string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		id := s.RootModule().Resources[name].Primary.ID
		if got := backend.tenantOf(id); got != tenant {
			return fmt.Errorf("%s is owned by workspace %q, want %q", name, got, tenant)
		}
		return nil
	}
}

func modelPriceImportID(name, workspaceID string) resource.ImportStateIdFunc {
	return func(s *terraform.State) (string, error) {
		return workspaceID + "/" + s.RootModule().Resources[name].Primary.ID, nil
	}
}

func TestAccModelPriceOrganizationRejectsWorkspaceID(t *testing.T) {
	if os.Getenv("TF_ACC") != "1" {
		t.Skip("set TF_ACC=1 to run the offline Terraform acceptance test")
	}
	config := func(workspaceID string) string {
		return fmt.Sprintf(`
provider "langsmith" {
  api_url = "http://127.0.0.1:1"
  api_key = "offline-test-key"
}

resource "terraform_data" "workspace" {
  input = null
}

resource "langsmith_model_price" "organization" {
  scope           = "organization"
  workspace_id    = %s
  name            = "gpt-4o"
  match_pattern   = "^gpt-4o$"
  prompt_cost     = 0.000002
  completion_cost = 0.000008
}
`, workspaceID)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
			"langsmith": providerserver.NewProtocol6WithError(New("test")()),
		},
		Steps: []resource.TestStep{{
			Config:      config(`"some-workspace"`),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`workspace_id cannot be set when scope is organization`),
		}, {
			// A value only known after apply must not fail validation.
			Config:             config("terraform_data.workspace.output"),
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		}},
	})
}

func TestModelPriceCostValidator(t *testing.T) {
	for _, tc := range []struct {
		input         string
		decimalColumn bool
		valid         bool
	}{
		{"0.0000025", true, true},
		{"0.123456789012", true, true},
		{"999999.999999999", true, true},
		{"0.0000000000001", true, false},    // 13 decimal places
		{"1000000", true, false},            // DECIMAL(18, 12) overflow
		{"0.0000000000000001", false, true}, // details are not DECIMAL(18, 12)
		{"0.1234567890123456789", false, true},
		{"0.15/1000000", true, true}, // Terraform computes this at 512 bits
		{"1/3", true, false},
		{"1e-400", false, false},
	} {
		dividend, divisor, _ := strings.Cut(tc.input, "/")
		number, _, err := big.ParseFloat(dividend, 10, modelPriceNumberPrecision, big.ToNearestEven)
		if err != nil {
			t.Fatal(err)
		}
		if divisor != "" {
			d, _, err := big.ParseFloat(divisor, 10, modelPriceNumberPrecision, big.ToNearestEven)
			if err != nil {
				t.Fatal(err)
			}
			number.Quo(number, d)
		}
		resp := validator.NumberResponse{}
		modelPriceCostValidator{decimalColumn: tc.decimalColumn}.ValidateNumber(context.Background(), validator.NumberRequest{Path: path.Root("cost"), ConfigValue: types.NumberValue(number)}, &resp)
		if resp.Diagnostics.HasError() == tc.valid {
			t.Errorf("%s (decimalColumn=%v): valid = %v, diagnostics = %v", tc.input, tc.decimalColumn, tc.valid, resp.Diagnostics)
		}
	}
}

func TestModelPriceStringValidators(t *testing.T) {
	for _, tc := range []struct {
		validator validator.String
		input     string
		valid     bool
	}{
		{modelPriceProviderValidator{}, "azure openai", true},
		{modelPriceProviderValidator{}, "", false},
		{modelPriceProviderValidator{}, " openai", false},
		{modelPriceProviderValidator{}, "\u00a0openai", false},
		{modelPriceProviderValidator{}, "openai\x1f", false},
		{modelPricePatternValidator{}, `^gpt-4o(-\d{4}-\d{2}-\d{2})?$`, true},
		{modelPricePatternValidator{}, "^gpt-4o(?!-mini)", false},
		{rfc3339MicrosecondValidator(), "2026-01-01T00:00:00.123456+05:30", true},
		{rfc3339MicrosecondValidator(), "2026-01-01T00:00:00.1234560Z", true},
		{rfc3339MicrosecondValidator(), "2026-01-01T00:00:00.1234567Z", false},
		{rfc3339MicrosecondValidator(), "2026-02-29T00:00:00Z", false},
		{rfc3339MicrosecondValidator(), "2026-01-01T00:00:00", false},
	} {
		resp := validator.StringResponse{}
		tc.validator.ValidateString(context.Background(), validator.StringRequest{Path: path.Root("value"), ConfigValue: types.StringValue(tc.input)}, &resp)
		if resp.Diagnostics.HasError() == tc.valid {
			t.Errorf("%T %q: valid = %v, diagnostics = %v", tc.validator, tc.input, tc.valid, resp.Diagnostics)
		}
	}
}
