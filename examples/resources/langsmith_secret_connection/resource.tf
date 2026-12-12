resource "langsmith_managed_tool_profile" "bot" {
  name = "Bot"
}

# An API key the bot profile's agents and their sandboxes use through Agent Auth.
resource "langsmith_secret_connection" "notion" {
  slug             = "notion-api"
  display_name     = "Notion API"
  owner_type       = "profile"
  owner_id         = langsmith_managed_tool_profile.bot.id
  value_wo         = trimspace(file("${path.module}/notion-token.txt"))
  value_wo_version = parseint(substr(filesha256("${path.module}/notion-token.txt"), 0, 12), 16)
}
