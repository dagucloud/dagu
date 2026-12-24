# A failed creation leaves a stack in ROLLBACK_COMPLETE, which has no role.
# Delete that stack before you run this again.
#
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
cat >dagu-identity-aws.yaml <<'DAGU_TEMPLATE'
# One template serves every server, so it holds no value of any. Its parameters
# name the server and the role.
AWSTemplateFormatVersion: "2010-09-09"
Description: >-
  An IAM role that one Dagu server assumes with the tokens it signs, and the
  OIDC provider that verifies them. The role trusts one sub. It gets no
  permission. Attach its policies separately. The Dagu server and its workers
  are one trust domain: whoever can write DAGs on this server can get a token
  for any of its DAGs, also when every run goes to workers. To separate teams,
  use separate Dagu servers.

Parameters:
  Issuer:
    Description: The issuer of the server's tokens, their iss.
    Type: String
    MaxLength: 255
    AllowedPattern: ^https://([A-Za-z0-9._~!$&'()+,;=-]|%[89A-Fa-f][0-9A-Fa-f])+(/+([A-Za-z0-9._~!$&'()+,;=:@\[\]-]|%[0-9A-Fa-f]{2})+)*$
    ConstraintDescription: Must be an https URL without a port, a query, a wildcard, or a trailing slash.
  Subject:
    Description: The sub of the tokens that may assume the role.
    Type: String
    AllowedPattern: ^server:[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}(:namespace:[A-Za-z0-9_-]+(:(dag|library|inline|test):[A-Za-z0-9_./-]+)?)?$
    ConstraintDescription: Must be the sub that Dagu prints for the DAG, the namespace, or the server.
  Audience:
    Description: The aud of the tokens.
    Type: String
    Default: sts.amazonaws.com
    MaxLength: 255
    AllowedPattern: ^[A-Za-z0-9][A-Za-z0-9._~:/@+-]*$
    ConstraintDescription: Must be the audience of the DAG's identity.
  RoleName:
    Description: The name of the role to create.
    Type: String
    MaxLength: 64
    AllowedPattern: ^[A-Za-z0-9_+=,.@-]+$
    ConstraintDescription: Must be a valid IAM role name.
  RolePath:
    Description: The path of the role to create.
    Type: String
    Default: /
    MaxLength: 512
    AllowedPattern: ^/([!-~]+/)?$
    ConstraintDescription: Must be a slash, or start and end with one.
  CreateOIDCProvider:
    Description: >-
      Whether to create the OIDC provider. Choose false when the account
      already has one for the issuer. That one must list the audience as a
      client ID, or AWS refuses every token.
    Type: String
    Default: "true"
    AllowedValues: ["true", "false"]

Conditions:
  CreatesProvider:
    Fn::Equals: [{Ref: CreateOIDCProvider}, "true"]

Resources:
  OIDCProvider:
    Type: AWS::IAM::OIDCProvider
    Condition: CreatesProvider
    # The roles of other stacks may use the provider, so it outlives this one.
    DeletionPolicy: RetainExceptOnCreate
    UpdateReplacePolicy: Retain
    Properties:
      Url: {Ref: Issuer}
      ClientIdList: [{Ref: Audience}]

  Role:
    Type: AWS::IAM::Role
    Properties:
      RoleName: {Ref: RoleName}
      Path: {Ref: RolePath}
      # The condition keys hold the issuer. Only Fn::Sub on the whole policy
      # can fill in a key. The parameters' patterns allow no quote or
      # backslash, so a value cannot change the policy's structure.
      AssumeRolePolicyDocument:
        Fn::Sub:
          - |
            {
              "Version": "2012-10-17",
              "Statement": [
                {
                  "Effect": "Allow",
                  "Principal": {
                    "Federated": "${ProviderArn}"
                  },
                  "Action": "sts:AssumeRoleWithWebIdentity",
                  "Condition": {
                    "StringEquals": {
                      "${ProviderId}:aud": "${Audience}",
                      "${ProviderId}:sub": "${Subject}"
                    }
                  }
                }
              ]
            }
          - ProviderId:
              Fn::Select:
                - 1
                - Fn::Split: ["https://", {Ref: Issuer}]
            ProviderArn:
              Fn::If:
                - CreatesProvider
                - {Ref: OIDCProvider}
                - Fn::Sub:
                    - arn:${AWS::Partition}:iam::${AWS::AccountId}:oidc-provider/${Id}
                    - Id:
                        Fn::Select:
                          - 1
                          - Fn::Split: ["https://", {Ref: Issuer}]

Outputs:
  RoleArn:
    Description: The role for the identity of the DAG.
    Value:
      Fn::GetAtt: [Role, Arn]
DAGU_TEMPLATE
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
