# The credential trusts one sub of one Dagu server. It grants no role of its
# own: the DAG gets every role that the application or managed identity has.
#
# Azure fetches the keys from the issuer, which must answer on the internet.
#
# Sign in to the tenant 11111111-2222-4333-8444-555555555555 first.
#
# Run this script in a Unix shell. On Windows, that is WSL.
#
# The Dagu server and its workers are one trust domain: whoever can write DAGs
# on this server can get a token for any of its DAGs, also when every run goes
# to workers. To separate teams, use separate Dagu servers.
(
set -e
echo 'Once per server: nothing. Azure trusts each sub by itself.' >&2

client_id=aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee
name=dagu-namespace-plant-334a2ecd
issuer='https://console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34'
sub='server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:plant'
audience='api://AzureADTokenExchange'
if ! managed_identity=$(az ad sp show --id="$client_id" --output=tsv \
  --query="alternativeNames[?starts_with(@, '/subscriptions/')] | [0]"); then
  echo "An application signs in through its service principal. If it has none, run 'az ad sp create --id=$client_id' first." >&2
  exit 1
fi
if [ -n "$managed_identity" ]; then
  subscription=${managed_identity#/subscriptions/}
  group=${subscription#*/*/}
  echo "Adding or updating the credential $name of the managed identity ${managed_identity##*/}: $sub" >&2
  az identity federated-credential create \
    --name="$name" \
    --identity-name="${managed_identity##*/}" \
    --resource-group="${group%%/*}" \
    --subscription="${subscription%%/*}" \
    --issuer="$issuer" \
    --subject="$sub" \
    --audiences="$audience"
  echo 'Per namespace: the managed identity trusts its sub.' >&2
  exit
fi
found=$(az ad app federated-credential list --id="$client_id" --output=tsv \
  --query="[?name=='$name'].name")
if [ -n "$found" ]; then
  # Azure cannot change the name of a credential, so this document has none.
  credential=$(cat <<EOF
{
  "issuer": "$issuer",
  "subject": "$sub",
  "audiences": ["$audience"]
}
EOF
)
  echo "Updating the credential $name of the application $client_id: $sub" >&2
  az ad app federated-credential update --id="$client_id" \
    --federated-credential-id="$name" --parameters="$credential"
else
  credential=$(cat <<EOF
{
  "name": "$name",
  "issuer": "$issuer",
  "subject": "$sub",
  "audiences": ["$audience"]
}
EOF
)
  echo "Adding the credential $name to the application $client_id: $sub" >&2
  az ad app federated-credential create --id="$client_id" --parameters="$credential"
fi
echo 'Per namespace: the application trusts its sub.' >&2
)
