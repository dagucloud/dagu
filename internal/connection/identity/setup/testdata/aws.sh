# This setup makes the role trust one sub of one Dagu server. A new role gets
# no permission. Attach its policies separately. A role that exists keeps its
# permissions and the subs that it trusts already. The script edits its trust
# policy with jq.
#
# AWS fetches the keys from the issuer, which must answer on the internet.
#
# Run this script in a Unix shell. On Windows, that is WSL.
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
need_jq() {
  if ! command -v jq >/dev/null; then
    echo "$1 exists, and this script needs jq to edit it. Install jq from https://jqlang.org and run the script again." >&2
    exit 1
  fi
}
account=111122223333
signed_in=$(aws sts get-caller-identity --query=Account --output=text)
if [ "$signed_in" != "$account" ]; then
  echo "The role is in account $account, and the AWS CLI is signed in to $signed_in." >&2
  exit 1
fi

issuer=console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34
provider='arn:aws:iam::111122223333:oidc-provider/console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34'
audience=sts.amazonaws.com
sub='server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:ops:dag:etl/nightly-backup'
statement=$(cat <<EOF
{
  "Effect": "Allow",
  "Principal": {"Federated": "$provider"},
  "Action": "sts:AssumeRoleWithWebIdentity",
  "Condition": {
    "StringEquals": {
      "${issuer}:aud": "$audience",
      "${issuer}:sub": "$sub"
    }
  }
}
EOF
)

if exists aws iam get-open-id-connect-provider --open-id-connect-provider-arn="$provider"; then
  echo "Adding the audience $audience to $provider, if it lacks it." >&2
  aws iam add-client-id-to-open-id-connect-provider \
    --cli-input-json "{\"OpenIDConnectProviderArn\": \"$provider\", \"ClientID\": \"$audience\"}"
else
  aws iam create-open-id-connect-provider \
    --cli-input-json "{\"Url\": \"https://$issuer\", \"ClientIDList\": [\"$audience\"]}"
fi
echo 'Once per server: IAM accepts the tokens of this Dagu server.' >&2

arn='arn:aws:iam::111122223333:role/dagu-backup'
role=dagu-backup
if ! exists aws iam get-role --role-name="$role"; then
  aws iam create-role \
    --role-name="$role" \
    --path=/ \
    --assume-role-policy-document="{\"Version\": \"2012-10-17\", \"Statement\": [$statement]}"
  echo 'Per DAG: the new role trusts its sub.' >&2
  exit
fi
found=$(aws iam get-role --role-name="$role" --query=Role.Arn --output=text)
if [ "$found" != "$arn" ]; then
  echo "The DAG names the role $arn, and the account has $found." >&2
  exit 1
fi
need_jq "The role $arn"
policy=$(aws iam get-role --role-name="$role" --query=Role.AssumeRolePolicyDocument --output=json)
edited=$(printf '%s\n' "$policy" | jq -r \
  --arg issuer "$issuer" --arg provider "$provider" --arg audience "$audience" --arg sub "$sub" \
  --argjson statement "$statement" '
  # IAM takes one value in place of a list of one.
  def list: if type == "array" then . else [. // empty] end;
  def subs: .Condition.StringEquals["\($issuer):sub"] | list;

  # The statement by which the role trusts this Dagu server. All DAGs share it,
  # since IAM limits the length of a policy.
  def trusts_server:
    .Effect == "Allow"
    and (.Principal | type == "object" and .Federated == $provider)
    and (.Action | list | index("sts:AssumeRoleWithWebIdentity") != null)
    and (.Condition.StringEquals["\($issuer):aud"] | list | index($audience) != null)
    and subs != [];

  .Statement |= list
  | (.Statement | map(trusts_server) | index(true)) as $shared
  | if any(.Statement[]; trusts_server and (subs | index($sub) != null)) then "unchanged"
    elif $shared != null then
      .Statement[$shared].Condition.StringEquals["\($issuer):sub"] |= list + [$sub]
    else .Statement += [$statement]
    end')
if [ "$edited" = unchanged ]; then
  echo 'Per DAG: the trust policy lists its sub already. dagu identity test shows if the role accepts it.' >&2
  exit
fi
echo "Adding to the trust policy of $arn: $sub" >&2
aws iam update-assume-role-policy --role-name="$role" --policy-document="$edited"
echo 'Per DAG: the trust policy lists its sub now. dagu identity test shows if the role accepts it.' >&2
)
