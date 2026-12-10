# Members are synced from the "langsmith-support" SCIM or SSO group.
resource "langsmith_user_group" "support" {
  name             = "Support"
  description      = "Customer support engineers"
  idp_group_name   = "langsmith-support"
  idp_sync_enabled = true
}
