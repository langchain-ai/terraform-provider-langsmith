# The owner and credential come from the connection's only secret credential. The next apply rewrites the secret from configuration.
terraform import langsmith_secret_connection.notion 'notion-api'
terraform import langsmith_secret_connection.notion '00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002'
