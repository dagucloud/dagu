# The credential trusts one sub of one Dagu server. It grants no role of its
# own: the DAG gets every role that the application or managed identity has.
#
# Azure fetches the keys from the issuer, which must answer on the internet.
#
# Sign in to the tenant 11111111-2222-4333-8444-555555555555 first.
#
# The Dagu server and its workers are one trust domain: whoever can write DAGs
# on this server can get a token for any of its DAGs, also when every run goes
# to workers. To separate teams, use separate Dagu servers.
(
set -e
client_id=aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee
found=$(az identity show \
  --name=dagu-loader \
  --resource-group='rg_(plant)' \
  --query=clientId \
  --output=tsv)
if [ "$found" != "$client_id" ]; then
  echo "The identity of the DAG is $client_id, and this managed identity is $found." >&2
  exit 1
fi
az identity federated-credential create \
  --name=dagu-namespace-ops-dag-etl-nightly-backup-ea7d712d \
  --identity-name=dagu-loader \
  --resource-group='rg_(plant)' \
  --issuer='https://console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34' \
  --subject='server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:ops:dag:etl/nightly-backup' \
  --audiences='api://AzureADTokenExchange'
)
