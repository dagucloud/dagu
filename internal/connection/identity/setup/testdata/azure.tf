# The credential trusts one sub of one Dagu server. It grants no role of its
# own: the DAG gets every role that the application or managed identity has.
#
# Azure fetches the keys from the issuer, which must answer on the internet.
#
# Apply it in the tenant 11111111-2222-4333-8444-555555555555.
#
# Add the setup of another sub as a file of its own. Removing a block from
# this file destroys what it made.
#
# The Dagu server and its workers are one trust domain: whoever can write DAGs
# on this server can get a token for any of its DAGs, also when every run goes
# to workers. To separate teams, use separate Dagu servers.

data "azuread_application" "dagu_namespace_plant_a312c895" {
  client_id = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
}

resource "azuread_application_federated_identity_credential" "dagu_namespace_plant_a312c895" {
  application_id = data.azuread_application.dagu_namespace_plant_a312c895.id
  display_name   = "dagu-namespace-plant-334a2ecd"
  issuer         = "https://console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34"
  subject        = "server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:plant"
  audiences      = ["api://AzureADTokenExchange"]
}
