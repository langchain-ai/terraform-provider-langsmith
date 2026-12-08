data "langsmith_workspace_role" "editor" {
  name = "WORKSPACE_USER"
}

resource "langsmith_user_group" "support" {
  name = "Support"
}

resource "langsmith_user_group_workspace_grant" "support_production" {
  user_group_id = langsmith_user_group.support.id
  workspace_id  = "11111111-1111-1111-1111-111111111111"
  role_id       = data.langsmith_workspace_role.editor.id
}
