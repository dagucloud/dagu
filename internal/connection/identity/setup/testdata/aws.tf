# The role trusts one sub of one Dagu server. It gets no permission. Attach
# its policies separately.
#
# AWS fetches the keys from the issuer, which must answer on the internet.
#
# While steps run on the host of the Dagu server, DAG authors can mint a token
# with any sub. A condition on one DAG or one namespace binds them only when
# every run goes to workers.

data "aws_caller_identity" "dagu" {
  lifecycle {
    postcondition {
      condition     = self.account_id == "111122223333"
      error_message = "The AWS provider uses another account than that of the role."
    }
  }
}

resource "aws_iam_openid_connect_provider" "dagu" {
  url            = "https://console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34"
  client_id_list = ["sts.amazonaws.com"]
}

resource "aws_iam_role" "dagu" {
  name = "dagu-backup"
  path = "/"

  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect = "Allow"
      Principal = {
        Federated = aws_iam_openid_connect_provider.dagu.arn
      }
      Action = "sts:AssumeRoleWithWebIdentity"
      Condition = {
        StringEquals = {
          "console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:aud" = "sts.amazonaws.com"
          "console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:sub" = "server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:ops:dag:etl/nightly-backup"
        }
      }
    }]
  })
}
