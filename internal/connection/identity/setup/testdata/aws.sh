# This setup makes the role trust one sub of one Dagu server. A new role gets
# no permission. Attach its policies separately. A role that exists keeps its
# permissions and the subs that it trusts already.
#
# AWS fetches the keys from the issuer, which must answer on the internet.
#
# The Dagu server and its workers are one trust domain: whoever can write DAGs
# on this server can get a token for any of its DAGs, also when every run goes
# to workers. To separate teams, use separate Dagu servers.
(
set -e
export AWS_PAGER=
exists() {
  if found=$("$@" 2>&1); then
    return
  fi
  case $found in
  *NoSuchEntity*) return 1 ;;
  esac
  echo "$found" >&2
  exit 1
}
account=111122223333
signed_in=$(aws sts get-caller-identity --query=Account --output=text)
if [ "$signed_in" != "$account" ]; then
  echo "The role is in account $account, and the AWS CLI is signed in to $signed_in." >&2
  exit 1
fi

if exists aws iam get-open-id-connect-provider --open-id-connect-provider-arn='arn:aws:iam::111122223333:oidc-provider/console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34'; then
  aws iam add-client-id-to-open-id-connect-provider --cli-input-json '{"ClientID":"sts.amazonaws.com","OpenIDConnectProviderArn":"arn:aws:iam::111122223333:oidc-provider/console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34"}'
else
  aws iam create-open-id-connect-provider --cli-input-json '{"ClientIDList":["sts.amazonaws.com"],"Url":"https://console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34"}'
fi
echo 'Once per server: IAM accepts the tokens of this Dagu server.' >&2

arn='arn:aws:iam::111122223333:role/dagu-backup'
role=dagu-backup
if exists aws iam get-role --role-name="$role"; then
  found=$(aws iam get-role --role-name="$role" --query=Role.Arn --output=text)
  if [ "$found" != "$arn" ]; then
    echo "The DAG names the role $arn, and the account has $found." >&2
    exit 1
  fi
  trusting=$(aws iam get-role --role-name="$role" --output=text \
    --query='length(Role.AssumeRolePolicyDocument | [Statement][] | [?Effect=='\''Allow'\'' && contains([Condition.StringEquals."console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:sub"][], '\''server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:ops:dag:etl/nightly-backup'\'') && contains([Condition.StringEquals."console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:aud"][], '\''sts.amazonaws.com'\'')])')
  if [ "$trusting" = 0 ]; then
    policy=$(aws iam get-role --role-name="$role" --output=json \
      --query='Role.AssumeRolePolicyDocument | {Policy: @, Own: ([Statement][] | [?Effect=='\''Allow'\'' && Principal.Federated=='\''arn:aws:iam::111122223333:oidc-provider/console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34'\'' && Action=='\''sts:AssumeRoleWithWebIdentity'\'' && contains([Condition.StringEquals."console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:aud"][], '\''sts.amazonaws.com'\'') && Condition.StringEquals."console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:sub"]) || `[{"Effect":"Allow","Principal":{"Federated":"arn:aws:iam::111122223333:oidc-provider/console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34"},"Action":"sts:AssumeRoleWithWebIdentity","Condition":{"StringEquals":{"console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:aud":"sts.amazonaws.com","console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:sub":[]}}}]`, Others: [Statement][] | [?!(Effect=='\''Allow'\'' && Principal.Federated=='\''arn:aws:iam::111122223333:oidc-provider/console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34'\'' && Action=='\''sts:AssumeRoleWithWebIdentity'\'' && contains([Condition.StringEquals."console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:aud"][], '\''sts.amazonaws.com'\'') && Condition.StringEquals."console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:sub")]} | merge(Policy, {Statement: [Others, Own[1:], merge(Own[0], {Condition: merge(Own[0].Condition, {StringEquals: merge(Own[0].Condition.StringEquals, {"console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:sub": [[Own[0].Condition.StringEquals."console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:sub"][], '\''server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:ops:dag:etl/nightly-backup'\''][]})})})][]})')
    aws iam update-assume-role-policy --role-name="$role" --policy-document="$policy"
  fi
else
  aws iam create-role \
    --role-name="$role" \
    --path=/ \
    --assume-role-policy-document='{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Principal": {
        "Federated": "arn:aws:iam::111122223333:oidc-provider/console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34"
      },
      "Action": "sts:AssumeRoleWithWebIdentity",
      "Condition": {
        "StringEquals": {
          "console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:aud": "sts.amazonaws.com",
          "console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:sub": "server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:ops:dag:etl/nightly-backup"
        }
      }
    }
  ]
}'
fi
echo 'Per DAG: the role trusts its sub.' >&2
)
