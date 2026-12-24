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
#
# This document needs version 4.65.0 or later of the azurerm provider.

data "azurerm_user_assigned_identity" "dagu_namespace_ops_dag_etl_nightly_backup_bf5000e2" {
  name                = "dagu-loader"
  resource_group_name = "rg_(plant)"

  lifecycle {
    postcondition {
      condition     = self.client_id == "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
      error_message = "The managed identity has another client ID than the identity of the DAG."
    }
  }
}

resource "azurerm_federated_identity_credential" "dagu_namespace_ops_dag_etl_nightly_backup_bf5000e2" {
  name                      = "dagu-namespace-ops-dag-etl-nightly-backup-ea7d712d"
  user_assigned_identity_id = data.azurerm_user_assigned_identity.dagu_namespace_ops_dag_etl_nightly_backup_bf5000e2.id
  issuer                    = "https://console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34"
  subject                   = "server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:ops:dag:etl/nightly-backup"
  audience                  = ["api://AzureADTokenExchange"]
}
