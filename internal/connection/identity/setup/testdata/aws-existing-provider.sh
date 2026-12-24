# The role trusts one sub of one Dagu server. It gets no permission. Attach
# its policies separately.
#
# AWS fetches the keys from the issuer, which must answer on the internet.
#
# The Dagu server and its workers are one trust domain: whoever can write DAGs
# on this server can get a token for any of its DAGs, also when every run goes
# to workers. To separate teams, use separate Dagu servers.
(
set -e
account=111122223333
signed_in=$(aws sts get-caller-identity --query=Account --output=text)
if [ "$signed_in" != "$account" ]; then
  echo "The role is in account $account, and the AWS CLI is signed in to $signed_in." >&2
  exit 1
fi
aws iam add-client-id-to-open-id-connect-provider \
  --cli-input-json '{
  "ClientID": "sts.amazonaws.com",
  "OpenIDConnectProviderArn": "arn:aws:iam::111122223333:oidc-provider/console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34"
}'
aws iam create-role \
  --role-name='dagu,backup+1@x' \
  --path=/ci/ \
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
          "console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:sub": "server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34"
        }
      }
    }
  ]
}'
)
