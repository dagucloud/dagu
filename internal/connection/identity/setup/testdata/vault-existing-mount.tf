# The role trusts one sub of one Dagu server. A new role gets no policy but
# the default one. Add token_policies separately.
#
# The auth mount serves this server alone.
#
# Configure the Vault provider without a namespace, leave VAULT_NAMESPACE
# unset, and set set_namespace_from_token to false, which needs version 5.11.0
# or later. Otherwise this setup can land below a namespace, where the DAG
# does not log in.
#
# Add the setup of another sub as a file of its own. Removing a block from
# this file destroys what it made.
#
# The Dagu server and its workers are one trust domain: whoever can write DAGs
# on this server can get a token for any of its DAGs, also when every run goes
# to workers. To separate teams, use separate Dagu servers.
#
# Check first that the mount has no role of this name. Terraform takes over a
# role that exists: the role keeps its policies, and trusts this sub instead of
# its own.
#
# This document holds no keys, since the auth mount exists. After a key
# rotation, update the keys of the mount: with a new script of this setup, or
# with a new one of the document that made the mount. Until then, the mount
# trusts the old keys, also a leaked one.

resource "vault_jwt_auth_backend_role" "dagu_dagu_19404fed" {
  backend         = "jwt"
  role_name       = "dagu"
  role_type       = "jwt"
  bound_audiences = ["vault"]
  bound_subject   = "server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34"
  bound_claims = {
    iss = "https://dagu.osaka.example.com:8443/oidc"
  }
  user_claim = "sub"
}
