# Save the template as dagu-identity-aws.yaml in the working directory first.
#
# A failed creation leaves a stack in ROLLBACK_COMPLETE, which has no role.
# Delete that stack before you run this again.
#
# The role trusts one sub of one Dagu server. It gets no permission. Attach
# its policies separately.
#
# AWS fetches the keys from the issuer, which must answer on the internet.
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
aws cloudformation create-stack \
  --region=us-east-1 \
  --stack-name=dagu-identity-dagu-backup-1-x-c84fcfbc \
  --template-body='file://dagu-identity-aws.yaml' \
  --capabilities=CAPABILITY_NAMED_IAM \
  --parameters='[
  {
    "ParameterKey": "Issuer",
    "ParameterValue": "https://console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34"
  },
  {
    "ParameterKey": "Subject",
    "ParameterValue": "server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34"
  },
  {
    "ParameterKey": "Audience",
    "ParameterValue": "sts.amazonaws.com"
  },
  {
    "ParameterKey": "RoleName",
    "ParameterValue": "dagu,backup+1@x"
  },
  {
    "ParameterKey": "RolePath",
    "ParameterValue": "/ci/"
  },
  {
    "ParameterKey": "CreateOIDCProvider",
    "ParameterValue": "false"
  }
]'
aws cloudformation wait stack-create-complete \
  --region=us-east-1 \
  --stack-name=dagu-identity-dagu-backup-1-x-c84fcfbc
)
