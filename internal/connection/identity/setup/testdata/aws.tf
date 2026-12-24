# The role trusts one sub of one Dagu server. It gets no permission. Attach
# its policies separately.
#
# AWS fetches the keys from the issuer, which must answer on the internet.
#
# Add the setup of another sub as a file of its own. Removing a block from
# this file destroys what it made.
#
# The Dagu server and its workers are one trust domain: whoever can write DAGs
# on this server can get a token for any of its DAGs, also when every run goes
# to workers. To separate teams, use separate Dagu servers.

data "aws_caller_identity" "dagu_dagu_backup_2d5c1d16" {
  lifecycle {
    postcondition {
      condition     = self.account_id == "111122223333"
      error_message = "The AWS provider uses another account than that of the role."
    }
  }
}

resource "aws_iam_openid_connect_provider" "dagu_dagu_backup_2d5c1d16" {
  url            = "https://console.dagu.sh/oidc/servers/0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34"
  client_id_list = ["sts.amazonaws.com"]

  depends_on = [data.aws_caller_identity.dagu_dagu_backup_2d5c1d16]
}

resource "aws_iam_role" "dagu_dagu_backup_2d5c1d16" {
  name = "dagu-backup"
  path = "/"

  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect = "Allow"
      Principal = {
        Federated = aws_iam_openid_connect_provider.dagu_dagu_backup_2d5c1d16.arn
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

  depends_on = [data.aws_caller_identity.dagu_dagu_backup_2d5c1d16]
}
