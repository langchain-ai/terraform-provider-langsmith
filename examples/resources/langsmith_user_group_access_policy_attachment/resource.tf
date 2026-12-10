resource "langsmith_user_group_access_policy_attachment" "production_reader" {
  user_group_id    = langsmith_user_group.support.id
  access_policy_id = langsmith_access_policy.production_reader.id
  workspace_id     = langsmith_user_group_workspace_grant.support_production.workspace_id

  lifecycle {
    replace_triggered_by = [langsmith_user_group_workspace_grant.support_production.created_at]
  }
}
