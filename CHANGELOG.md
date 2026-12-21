# Changelog

## [0.0.26](https://github.com/langchain-ai/terraform-provider-langsmith/compare/v0.0.25...v0.0.26) (2026-12-21)


### Features

* **agent-auth:** private_key_jwt for workspace OAuth providers ([361aa21](https://github.com/langchain-ai/terraform-provider-langsmith/commit/361aa21cfcdb8b4e87de838d87e4344067d93ee1))


### Bug Fixes

* **terraform:** set allowed_origins on OAuth connections; allow Modal's ([f6ec349](https://github.com/langchain-ai/terraform-provider-langsmith/commit/f6ec349d2268ac3f37137d8e31551890a2cdb9b8))
* **terraform:** set authorization_params on OAuth connections; bind Modal MCP resource ([6e7c748](https://github.com/langchain-ai/terraform-provider-langsmith/commit/6e7c7486a1b865699296ba8bb799d382ea863df2))

## [0.0.25](https://github.com/langchain-ai/terraform-provider-langsmith/compare/v0.0.24...v0.0.25) (2026-12-16)


### Features

* **terraform:** langsmith_secret_connection, and Robin's Notion token in Terraform ([efc153f](https://github.com/langchain-ai/terraform-provider-langsmith/commit/efc153fba446b0b970b5ac8a635a5c2855f80d2c))

## [0.0.24](https://github.com/langchain-ai/terraform-provider-langsmith/compare/v0.0.23...v0.0.24) (2026-12-13)


### Features

* **terraform:** langsmith_secret_connection, and Robin's Notion token in Terraform ([efc153f](https://github.com/langchain-ai/terraform-provider-langsmith/commit/efc153fba446b0b970b5ac8a635a5c2855f80d2c))
* **terraform:** let deployment env vars be marked as build variables (LSD-2230) ([27f8e4e](https://github.com/langchain-ai/terraform-provider-langsmith/commit/27f8e4e05b9ac716f4472d82c523ab6070cc6898))


### Bug Fixes

* **terraform:** restore raw gateway policy configuration ([6fe1b99](https://github.com/langchain-ai/terraform-provider-langsmith/commit/6fe1b992122ad36bc8d1e90aa931709641069af9))

## [0.0.23](https://github.com/langchain-ai/terraform-provider-langsmith/compare/v0.0.22...v0.0.23) (2026-12-11)


### Features

* **authz:** switch checks to the renamed permissions [resolves ENT-2053] ([c951c39](https://github.com/langchain-ai/terraform-provider-langsmith/commit/c951c3930dfb609ca6eddf0baa985695566c3c44))
* **terraform:** add sandbox settings to langsmith_evaluator code evaluators ([69987aa](https://github.com/langchain-ai/terraform-provider-langsmith/commit/69987aa2f7a776ace05674235ce5d5386dc63889))
* **terraform:** link whole servers in managed tool kits ([f4ac4ae](https://github.com/langchain-ai/terraform-provider-langsmith/commit/f4ac4ae5136701bc8c973b80fbc8a9deae997f7f))
* **terraform:** manage LangSmith user groups and access ([acbfa45](https://github.com/langchain-ai/terraform-provider-langsmith/commit/acbfa4584af6ee139b9136ab653a57039a6b3823))
* **terraform:** plan langsmith roots without reading secrets ([396237b](https://github.com/langchain-ai/terraform-provider-langsmith/commit/396237beeaa290f607b64391642e85d5bb19f5a9))
* **terraform:** send each deployment env var's type (LSD-1956) ([28f3938](https://github.com/langchain-ai/terraform-provider-langsmith/commit/28f3938383b1781709c053d67a628022b70df2c8))
* **terraform:** support group_by = "trajectory_id" on langsmith_run_rule ([e10e5c4](https://github.com/langchain-ai/terraform-provider-langsmith/commit/e10e5c40385b2bf71f04612ac2cae8fa7eef948f))

## [0.0.21](https://github.com/langchain-ai/terraform-provider-langsmith/compare/v0.0.20...v0.0.21) (2026-11-23)


### Features

* add logo_path to langsmith_managed_tool_server to upload a server logo ([e116280](https://github.com/langchain-ai/terraform-provider-langsmith/commit/e1162804873a9106941c93ab71b8b366ac30a824))
* **terraform:** add langsmith_tunnel and langsmith_relay resources ([3ded432](https://github.com/langchain-ai/terraform-provider-langsmith/commit/3ded432687267283d19011b45a72c3cfbbee2164))

## [0.0.20](https://github.com/langchain-ai/terraform-provider-langsmith/compare/v0.0.19...v0.0.20) (2026-11-18)


### Features

* add team subjects to LLM gateway policies ([7b36072](https://github.com/langchain-ai/terraform-provider-langsmith/commit/7b36072985b67699c954b3ba02999c20ff422b52))
* **deployments:** give Robin's bot kit Linear through Robin's own Linear app ([137a771](https://github.com/langchain-ai/terraform-provider-langsmith/commit/137a77169a06ace70e39e06a4be17bb04ea54779))
* manage LangSmith Managed Tools servers, profiles and kits with Terraform; set up Robin's bot kit ([5cb1162](https://github.com/langchain-ai/terraform-provider-langsmith/commit/5cb1162849c949a844e844e4bedcc292eafdf5d1))
* **terraform:** add tracing key lifecycle resource ([3e053e2](https://github.com/langchain-ai/terraform-provider-langsmith/commit/3e053e2bc2a22d53eea45ac1d9c9756db656742d))
* **terraform:** target deployments to agent environments ([2e42df1](https://github.com/langchain-ai/terraform-provider-langsmith/commit/2e42df150fa5526a6546985a2806ad8b17b834db))


### Bug Fixes

* **terraform:** keep prior state when the API masks deployment environment values ([314d69e](https://github.com/langchain-ai/terraform-provider-langsmith/commit/314d69e49fd34d07b1b4bef4e27cf911f9c76a09))

## [0.0.19](https://github.com/langchain-ai/terraform-provider-langsmith/compare/v0.0.18...v0.0.19) (2026-11-08)


### Features

* count Terraform provider requests as a terraform client ([bdf1796](https://github.com/langchain-ai/terraform-provider-langsmith/commit/bdf1796739e0f9f9761109e8c40f3aa636e3787d))
* **terraform:** manage registry agents and expose environments ([6420a9f](https://github.com/langchain-ai/terraform-provider-langsmith/commit/6420a9f66ecdd3999512de55f980e914c3403f57))
* **terraform:** support data_plane_id on langsmith_workspace ([71932ae](https://github.com/langchain-ai/terraform-provider-langsmith/commit/71932ae235d7aa11485d2f6718140e532480a28a))

## [0.0.18](https://github.com/langchain-ai/terraform-provider-langsmith/compare/v0.0.17...v0.0.18) (2026-10-30)


### Bug Fixes

* **terraform:** preserve role permission order when grants are unchanged ([1cb78d9](https://github.com/langchain-ai/terraform-provider-langsmith/commit/1cb78d9b99fa3f1445454ec7f6b088a4d6224c04))
* **terraform:** recover memberships after workspace deletion ([8c1683e](https://github.com/langchain-ai/terraform-provider-langsmith/commit/8c1683e521fa03baad78acf18d859b6f0987ef35))

## [0.0.17](https://github.com/langchain-ai/terraform-provider-langsmith/compare/v0.0.16...v0.0.17) (2026-10-26)


### Bug Fixes

* allow empty workspace role descriptions ([5ec8daf](https://github.com/langchain-ai/terraform-provider-langsmith/commit/5ec8dafd0606c0d9b97dafe6fa3564107f71096a))
* allow empty workspace role descriptions ([099f3c8](https://github.com/langchain-ai/terraform-provider-langsmith/commit/099f3c85e5a2348f5bd2394f551c74b0cd4dddc8))
* **terraform:** create workspace memberships for pending org invites ([ec46f23](https://github.com/langchain-ai/terraform-provider-langsmith/commit/ec46f2365ef576959672c123d652ba545844f3f8))

## v0.0.6 (2026-08-10)

v0.0.6 adds Terraform support for LangSmith resource tags and attribute-based access control (ABAC). You can now define workspace-scoped tags, apply them to LangSmith resources, create organization-scoped access policies based on those tags, and attach policies to workspace roles.

### New resources

- [`langsmith_tag_key`](docs/resources/tag_key.md) manages a reusable tag key in the provider's configured workspace.
- [`langsmith_tag_value`](docs/resources/tag_value.md) manages values for a tag key.
- [`langsmith_tagging`](docs/resources/tagging.md) applies a tag value to a supported LangSmith resource. Tag assignments have an independent lifecycle, so they can be changed without recreating their key or value.
- [`langsmith_tag`](docs/resources/tag.md) provides a convenient combined lifecycle for a dedicated tag key and value.
- [`langsmith_access_policy`](docs/resources/access_policy.md) manages an organization-scoped ABAC policy. Policies support `allow` and `deny` effects, multiple condition groups, and tag comparisons including exact, case-insensitive, pattern-matching, and “if exists” operators.
- [`langsmith_access_policy_attachment`](docs/resources/access_policy_attachment.md) attaches an access policy to a workspace role. Attachments are managed separately so a policy can be shared across roles and role assignments can change without recreating the policy.

All six resources support import, making it possible to bring existing tags, tag assignments, policies, and policy attachments under Terraform management.

### Reliability and testing

- Added lifecycle recovery for the new resources when remote objects are removed outside Terraform.
- Added an offline end-to-end Terraform acceptance suite covering create, update, no-op plans, replacement, removal, and destroy behavior for the new resources.

There are no breaking configuration changes for existing provider resources in this release.

[Full comparison](https://github.com/langchain-ai/terraform-provider-langsmith/compare/v0.0.5...v0.0.6)
