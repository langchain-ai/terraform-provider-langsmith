variable "datadog_api_key" {
  type      = string
  sensitive = true
}

variable "datadog_application_key" {
  type      = string
  sensitive = true
}

# Every caller in the workspace, including people calling a kit as
# themselves, uses this credential for the server.
resource "langsmith_managed_tool_server_credential" "datadog" {
  workspace_id = "00000000-0000-0000-0000-000000000000"
  server_id    = langsmith_managed_tool_server.datadog.id
  fields = {
    DD_API_KEY         = var.datadog_api_key
    DD_APPLICATION_KEY = var.datadog_application_key
  }
}
