# Save the template as dagu-identity-aws.yaml in the working directory first.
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
aws cloudformation deploy \
  --template-file=dagu-identity-aws.yaml \
  --stack-name=dagu-identity-dagu-backup-1-x \
  --capabilities=CAPABILITY_NAMED_IAM \
  --parameter-overrides \
  'Issuer=https://console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34' \
  'Subject=server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34' \
  'Audience=sts.amazonaws.com' \
  'RoleName=dagu,backup+1@x' \
  'RolePath=/ci/' \
  'CreateOIDCProvider=false'
)
