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
az ad app federated-credential create \
  --id=aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee \
  --parameters='{
  "name": "dagu-namespace-plant-334a2ecd",
  "issuer": "https://console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34",
  "subject": "server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:plant",
  "audiences": [
    "api://AzureADTokenExchange"
  ]
}'
