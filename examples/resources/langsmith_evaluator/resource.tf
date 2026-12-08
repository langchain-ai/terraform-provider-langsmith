resource "langsmith_evaluator" "example" {
  workspace_id = "11111111-1111-1111-1111-111111111111"
  name         = "tool call counts"
  type         = "code"

  code_evaluator = {
    language = "javascript"
    code     = <<-EOT
      function performEval(run) {
        const outputs = (run && run.outputs) || {}
        return { ok: outputs.error ? 0 : 1 }
      }
    EOT
  }
}

# A thread evaluator that runs in a sandbox with network access, installs
# packages, and calls an outside API with a workspace secret it never reads.
# Attach it to a langsmith_run_rule with group_by = "thread_id".
resource "langsmith_evaluator" "sandbox" {
  workspace_id = "11111111-1111-1111-1111-111111111111"
  name         = "thread detector"
  type         = "code"

  code_evaluator = {
    advanced_features_enabled = true
    dependencies              = "httpx==0.28.1\n"
    code_evaluator_input      = "thread"
    workspace_secrets_keys    = ["JUDGE_API_KEY"]
    code                      = <<-EOT
      def evaluate(ctx):
          return {"key": "thread_seen", "score": 1}
    EOT
  }
}
