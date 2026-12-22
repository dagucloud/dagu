# The role trusts one sub of one Dagu server. It gets no policy but the
# default one. Add token_policies separately.
#
# The auth mount serves this server alone.

resource "vault_jwt_auth_backend_role" "dagu" {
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
