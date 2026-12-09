# Register a container-image registry that sandboxes pull images from.
# Credentials are write-only: the API never returns them, so they live in
# (sensitive) Terraform state — use encrypted remote state.
resource "langsmith_sandbox_registry" "docker_hub" {
  workspace_id = var.workspace_id
  name         = "docker-hub"
  url          = "https://index.docker.io/v1/"
  username     = var.registry_username
  password     = var.registry_password
}

# Or keep the password out of plans and state: send it write-only, and change
# password_wo_version to send a new one.
resource "langsmith_sandbox_registry" "gar" {
  workspace_id        = var.workspace_id
  name                = "gar"
  url                 = "https://us-docker.pkg.dev"
  username            = "_json_key"
  password_wo         = var.gar_service_account_json
  password_wo_version = 1
}
