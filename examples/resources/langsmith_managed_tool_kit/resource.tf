resource "langsmith_managed_tool_kit" "agent" {
  name        = "Support agent"
  description = "Tools for the support agent."

  tools = [
    {
      server_id = langsmith_managed_tool_server.api_key.id
      tool_name = "search_tickets"
    },
    {
      server_id    = langsmith_managed_tool_server.api_key.id
      tool_name    = "get_ticket"
      exposed_name = "Get ticket"
    },
  ]
}

resource "langsmith_managed_tool_kit" "whole_servers" {
  name        = "Research agent"
  description = "Every tool of the linked servers, including ones they add later."

  servers = [
    {
      server_id     = langsmith_managed_tool_server.api_key.id
      exclude_tools = ["delete_ticket"]
    },
    {
      builtin_server_key = "parallel"
    },
  ]
}

output "kit_mcp_path" {
  value = langsmith_managed_tool_kit.agent.mcp_path
}
