resource "langsmith_gateway_policy" "monthly_spend_cap" {
  name        = "monthly-spend-cap"
  description = "Block requests once workspace monthly spend exceeds the limit."
  action      = "block"

  config = {
    spend_cap = {
      window    = "monthly"
      limit_usd = 100
    }
  }

  subject_matchers = [{
    key   = "workspace_id"
    value = "00000000-0000-0000-0000-000000000000"
  }]
}

resource "langsmith_gateway_policy" "burst_and_sustained_rate_limit" {
  name        = "burst-and-sustained-rate-limit"
  description = "Block requests once a API key exceeds request or token limits"
  action      = "block"

  config = {
    rate_limit = {
      version = 1
      limits = [
        { # optional: caps requests within a minute
          metric = "requests"
          window = "minute"
          value  = 25
        },
        { # optional: caps request volume over an hour
          metric = "requests"
          window = "hour"
          value  = 1000
        },
        { # optional: caps tokens within a minute
          metric = "tokens"
          window = "minute"
          value  = 50000
        },
        { # optional: caps token volume over an hour
          metric = "tokens"
          window = "hour"
          value  = 2000000
        },
      ]
    }
  }

  subject_matchers = [{
    key   = "api_key_id"
    value = "00000000-0000-0000-0000-000000000000"
  }]
}

resource "langsmith_gateway_policy" "model_access" {
  name        = "workspace-model-access"
  description = "Only allow selected OpenAI models and every Anthropic model."
  action      = "block"

  config = {
    model_access = {
      providers = {
        openai = {
          access         = "selected"
          allowed_models = ["gpt-5.4", "gpt-5-mini"]
        }
        anthropic = {
          access = "all"
        }
      }
    }
  }

  subject_matchers = [{
    key   = "workspace_id"
    value = "00000000-0000-0000-0000-000000000000"
  }]
}

resource "langsmith_gateway_policy" "pii_and_secrets_guard" {
  name        = "pii-and-secrets-guard"
  description = "Block requests that contain detected PII or secrets."
  action      = "block"

  config = {
    guard = {
      version = 1
      detect = {
        pii     = { enabled = true }
        secrets = true
      }
      timeout_seconds = 3
      timeout_action  = "allow"
    }
  }

  subject_matchers = [{
    key   = "workspace_id"
    value = "00000000-0000-0000-0000-000000000000"
  }]
}

# raw_config is for policy types or config fields that the provider doesn't support yet.
# The JSON is sent to the API as-is.
resource "langsmith_gateway_policy" "multi_window_spend_cap" {
  name        = "multi-window-spend-cap"
  description = "Block requests once workspace daily or monthly spend exceeds the limit."
  action      = "block"

  raw_config = {
    spend_cap = jsonencode({
      version = 2
      limits = [
        { window = "daily", limit_usd = 10 },
        { window = "monthly", limit_usd = 200 },
      ]
    })
  }

  subject_matchers = [{
    key   = "workspace_id"
    value = "00000000-0000-0000-0000-000000000000"
  }]
}
