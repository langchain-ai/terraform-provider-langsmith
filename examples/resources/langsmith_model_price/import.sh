# Import a workspace or organization price by ID, using the provider's workspace.
# Organization prices are found through any workspace in the organization.
terraform import langsmith_model_price.gpt_4o 00000000-0000-0000-0000-000000000002

# Import a price owned by another workspace.
terraform import langsmith_model_price.gpt_4o_research 00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000003
