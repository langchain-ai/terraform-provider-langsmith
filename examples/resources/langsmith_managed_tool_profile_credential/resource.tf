variable "api_key_mcp_token" {
  type      = string
  sensitive = true
}

resource "langsmith_managed_tool_profile_credential" "agent" {
  profile_id = langsmith_managed_tool_profile.agent.id
  server_id  = langsmith_managed_tool_server.api_key.id
  fields = {
    Authorization = "Bearer ${var.api_key_mcp_token}"
  }
}

# Or keep the values out of plans and state: write them write-only, and change
# fields_wo_version to rewrite them.
resource "langsmith_managed_tool_profile_credential" "agent_write_only" {
  profile_id = langsmith_managed_tool_profile.agent.id
  server_id  = langsmith_managed_tool_server.other_api_key.id
  fields_wo = {
    Authorization = "Bearer ${var.api_key_mcp_token}"
  }
  fields_wo_version = 1
}
