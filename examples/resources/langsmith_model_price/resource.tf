# Applies to every workspace in the organization of the provider's API key.
resource "langsmith_model_price" "gpt_4o" {
  scope           = "organization"
  name            = "gpt-4o (negotiated rate)"
  match_pattern   = "^gpt-4o$"
  model_provider  = "openai"
  prompt_cost     = 0.000002
  completion_cost = 0.000008

  prompt_cost_details = {
    cache_read = 0.000001
  }
}

# Overrides the organization price for one workspace.
resource "langsmith_model_price" "gpt_4o_research" {
  workspace_id    = "00000000-0000-0000-0000-000000000001"
  name            = "gpt-4o (research contract)"
  match_pattern   = "^gpt-4o$"
  model_provider  = "openai"
  prompt_cost     = 0.0000015
  completion_cost = 0.000006
}

# A standard price and a long-context tier for requests with more than
# 200,000 input tokens. They share name, match_pattern, match_path,
# model_provider and start_time, so LangSmith treats them as one model.
locals {
  claude_sonnet = {
    name           = "claude-sonnet-4"
    match_pattern  = "^claude-sonnet-4"
    model_provider = "anthropic"
  }
}

resource "langsmith_model_price" "claude_sonnet" {
  scope           = "organization"
  name            = local.claude_sonnet.name
  match_pattern   = local.claude_sonnet.match_pattern
  model_provider  = local.claude_sonnet.model_provider
  prompt_cost     = 0.000003
  completion_cost = 0.000015
}

resource "langsmith_model_price" "claude_sonnet_long_context" {
  scope               = "organization"
  name                = local.claude_sonnet.name
  match_pattern       = local.claude_sonnet.match_pattern
  model_provider      = local.claude_sonnet.model_provider
  prompt_tokens_above = 200000
  prompt_cost         = 0.000006
  completion_cost     = 0.0000225
}
