# Terraform Provider for LangSmith

This is the first-party LangSmith Terraform provider.

This repository receives reviewed source exports through Copybara. Report bugs
and propose changes through GitHub issues here; maintainers incorporate changes
in the development source before exporting them. Public-only source edits are
overwritten by the next export. Releases remain on this repository’s `v*` tags.

The provider currently includes:

- Provider configuration that delegates auth, endpoint, workspace, and profile loading to the official LangSmith Go SDK.
- `data.langsmith_info`, which probes `/api/v1/info`.
- `data.langsmith_project`, which resolves a tracing project/session by exact name.
- `data.langsmith_org`, which reads the current organization.
- `data.langsmith_workspace`, which looks up workspaces by `id` or `display_name`.
- `data.langsmith_org_role`, which looks up organization roles by `name` or `display_name`.
- `data.langsmith_workspace_role`, which looks up workspace roles by `name` or `display_name`.
- `data.langsmith_permissions`, which lists role permission names by access scope.
- `langsmith_workspace`, which manages LangSmith workspaces.
- `langsmith_workspace_role`, which manages custom workspace-scoped roles.
- `langsmith_alert_rule`, with create/read/update/delete/import support for `/v1/platform/alerts/{session_id}`.
- `langsmith_org_membership`, which manages desired org membership by email and org role.
- `langsmith_workspace_membership`, which manages desired workspace membership by workspace, email, and workspace role.
- `langsmith_tag_key`, `langsmith_tag_value`, and `langsmith_tagging`, which manage the independent resource-tag lifecycles.
- `langsmith_tag`, a convenience resource that owns one tag key and one value.
- `langsmith_access_policy`, which manages ABAC access policies.
- `langsmith_access_policy_attachment`, which attaches an access policy to a workspace role.
- `langsmith_user_group`, which manages organization-wide user groups and their optional IdP mapping.
- `langsmith_user_group_workspace_grant`, which gives an organization-wide user group a role in a workspace.
- `langsmith_user_group_access_policy_attachment`, which attaches an access policy directly to a user group.
- `langsmith_gateway_policy`, which manages LLM Gateway policies.
- `langsmith_model_price`, which manages custom model prices for a workspace or an organization.
- `langsmith_service_key`, which manages organization service keys (org-wide or workspace-scoped).
- `langsmith_tunnel` and `langsmith_relay`, which manage organization private network connections.
- `langsmith_deployment`, which manages the desired state of a LangGraph deployment through the LangSmith API.
- `data.langsmith_deployment_revision` and `data.langsmith_deployment_revisions`, which read the service-owned revision history of a deployment.
- `langsmith_managed_tool_server`, which manages workspace MCP servers with public, OAuth, or API key header (`secret`) connections.
- `langsmith_managed_tool_profile` and `langsmith_managed_tool_profile_credential`, which manage Managed Tools profiles for agents and their API key credentials.
- `langsmith_managed_tool_kit`, which manages workspace tool kits exposed through one MCP endpoint.
- `langsmith_oauth_connection`, which manages authorization-code OAuth apps without storing client secrets in state.
- `langsmith_agent`, which manages LangSmith agents.
- `data.langsmith_agent`, which reads existing agents and their environments.

## Managed tools and OAuth connections

Use `langsmith_oauth_connection` to register a manual authorization-code OAuth app and `langsmith_managed_tool_server` to expose an upstream MCP server through LangSmith Managed Tools. The [Gong example](examples/gong/) connects the resources and documents the Gong-side registration and user-consent steps.

Managed Tools must be enabled for the organization. Catalog provisioning requires a user-owned API key with the appropriate workspace permissions; service-account keys cannot create or delete managed servers. Both resources support an optional `workspace_id` override.

For agents and other non-user callers, create a `langsmith_managed_tool_profile`, store API key header values for each `secret` server with `langsmith_managed_tool_profile_credential`, and select tools with `langsmith_managed_tool_kit`. Callers use the kit with their LangSmith API key and the `X-LangSmith-Profile` header. LangSmith never returns credential values, so Terraform rewrites them only when the configured values change.

OAuth client secrets are read from the environment variable named by `client_secret_env` and are not stored in Terraform state. Increment `client_secret_version` when rotating that environment value; the new secret is sent in place. Provider-setting changes update the owned OAuth app in place, so users keep their authorizations, except after a `client_id` change, whose refresh tokens no longer work; only `slug` and `workspace_id` changes replace the connection. Terraform does not complete user consent or store access tokens.

## Maintainer documentation

- [Release process](.github/RELEASING.md)

## Resource Tags and ABAC

Use the independent resources when tag keys or values are shared. `langsmith_tag` is a convenience lifecycle for a dedicated key and value; taggings remain separate so changing the tagged resource does not recreate the key or value.

Access policies are organization-scoped, while tag keys, values, and taggings are scoped to the workspace selected by the provider. Manage each workspace-role association independently with `langsmith_access_policy_attachment`.

## Access Management Resources

Organization creation is not supported by the LangSmith API, so the provider reads the current organization from the configured SDK context.

Membership resources are keyed by normalized email and expose `status` as computed state:

- `pending` means LangSmith has an outstanding invite.
- `active` means the invite has been accepted and LangSmith returned an active membership record.

This keeps resource IDs stable when a user accepts an invite. `langsmith_workspace_membership` creates active workspace membership only after the email has an accepted organization membership; it does not create pending workspace invites because the batch invite API also chooses organization role behavior.

Example:

```hcl
data "langsmith_org_role" "org_user" {
  name = "ORGANIZATION_USER"
}

data "langsmith_workspace_role" "workspace_user" {
  name = "WORKSPACE_USER"
}

resource "langsmith_workspace" "dev" {
  display_name  = "Access Management Dev"
  tenant_handle = "access-management-dev"
}

resource "langsmith_org_membership" "alice" {
  email   = "alice@langchain.dev"
  role_id = data.langsmith_org_role.org_user.id
}

resource "langsmith_workspace_membership" "alice_dev" {
  workspace_id = langsmith_workspace.dev.id
  email        = "alice@langchain.dev"
  role_id      = data.langsmith_workspace_role.workspace_user.id
}
```

## Access Management Data Sources

Built-in system roles are read-only and should be referenced with `data.langsmith_org_role` or `data.langsmith_workspace_role` rather than managed as custom roles. Custom roles are currently workspace-scoped and managed with `langsmith_workspace_role`.

```hcl
data "langsmith_org" "current" {}

data "langsmith_workspace" "dev" {
  display_name = "Access Management Dev"
}

data "langsmith_org_role" "org_user" {
  name = "ORGANIZATION_USER"
}

data "langsmith_workspace_role" "workspace_user" {
  name = "WORKSPACE_USER"
}

data "langsmith_permissions" "available" {}

resource "langsmith_workspace_role" "project_operator" {
  display_name = "Project Operator"
  description  = "Can read and create projects"
  permissions  = [
    "projects:read",
    "projects:create",
  ]
}
```

Existing memberships can be imported by email:

```shell
terraform import langsmith_org_membership.alice alice@langchain.dev
terraform import langsmith_workspace_membership.alice_dev <workspace_id>/alice@langchain.dev
```

The synthetic IDs are also accepted:

```shell
terraform import langsmith_org_membership.alice org/current/email/alice@langchain.dev
terraform import langsmith_workspace_membership.alice_dev workspace/<workspace_id>/email/alice@langchain.dev
```

## Service Keys

`langsmith_service_key` manages LangSmith service keys via `/api/v1/orgs/current/service-keys`.

- Omit `workspaces` for an organization-wide key; set `workspaces` for workspace-scoped access (`org_role_id` conflicts with `workspaces`).
- `role_id` / `org_role_id` are optional; the API defaults to Workspace Admin and Organization User when omitted.
- `description`, `expires_at`, and `workspaces` require replace; roles can be updated in place.
- `key` is sensitive and only returned on create; import cannot recover it.

```hcl
data "langsmith_workspace_role" "viewer" {
  name = "WORKSPACE_VIEWER"
}

data "langsmith_org_role" "viewer" {
  name = "ORGANIZATION_VIEWER"
}

resource "langsmith_service_key" "org_wide" {
  description = "CI / automation org-wide key"
}

resource "langsmith_service_key" "workspace" {
  description = "workspace-scoped key"
  workspaces  = ["11111111-1111-1111-1111-111111111111"]
  role_id     = data.langsmith_workspace_role.viewer.id
}

resource "langsmith_service_key" "org_wide_custom_roles" {
  description = "org-wide key with viewer roles"
  role_id     = data.langsmith_workspace_role.viewer.id
  org_role_id = data.langsmith_org_role.viewer.id
}
```

```shell
terraform import langsmith_service_key.org_wide <service_key_id>
```

## Local development

Build the provider:

```shell
make build
```

Use a Terraform CLI development override:

```hcl
provider_installation {
  dev_overrides {
    "langchain-ai/langsmith" = "/absolute/path/to/terraform-provider-langsmith/bin"
  }
  direct {}
}
```

Then point Terraform at the override file with `TF_CLI_CONFIG_FILE`.

For local LangSmith testing, the SDK will use `LANGSMITH_PROFILE`, the current profile in `~/.langsmith/config.json`, or an explicitly configured profile:

```hcl
provider "langsmith" {
  profile = "local"
}
```

For non-local usage, prefer environment variables:

- `LANGSMITH_API_KEY`
- `LANGSMITH_ENDPOINT`
- `LANGSMITH_WORKSPACE_ID` or `LANGSMITH_TENANT_ID`

With those variables set, the provider can be empty:

```hcl
provider "langsmith" {}
```

Webhook actions can include non-sensitive URLs directly in `config_json`. Use `url_env` when a webhook URL should be kept out of Terraform state; the provider reads that environment variable during create/update, removes `url` from state after reads, and detects rotations of the referenced value during planning.

Run the opt-in local CRUD smoke test with a LangSmith CLI profile:

```shell
LANGSMITH_PROVIDER_ACC=1 LANGSMITH_PROFILE=local TEST_LANGSMITH_WEBHOOK_URL=https://example.com/webhook go test ./internal/provider -run TestAccAlertRuleCRUDLocal -count=1 -v
```

The smoke test creates, updates, deletes, and then cleans up a temporary local tracing project/session and alert rule.

Run the spend_cap gateway policy smoke against a live LangSmith (requires the `terraform` CLI and SDK auth via env/profile). Invocation is documented on `internal/provider/gateway_policy_resource_test.go`.

Run the ABAC and resource-tag acceptance lifecycle entirely offline with Terraform 1.11.2:

```shell
TF_ACC=1 go test ./internal/provider -run '^TestAccABACResourcesOffline$' -count=1 -v
```

This test uses an in-process contract server and exercises Terraform create, update, optional-description clearing, access-policy attachment replacement/removal, no-op planning, and destroy for `langsmith_tag_key`, `langsmith_tag_value`, `langsmith_tagging`, `langsmith_tag`, `langsmith_access_policy`, and `langsmith_access_policy_attachment`. It does not use LangSmith credentials or contact a deployed environment.
