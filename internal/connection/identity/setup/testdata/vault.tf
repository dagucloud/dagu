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
# Terraform needs the part that is per server in one place only. Leave it out
# of the setup of another DAG. Removing a block from a file destroys what it
# made.
#
# The Dagu server and its workers are one trust domain: whoever can write DAGs
# on this server can get a token for any of its DAGs, also when every run goes
# to workers. To separate teams, use separate Dagu servers.

# Once per server: the auth mount accepts the tokens of this Dagu server. It
# holds the keys that the server publishes now. After a key rotation, replace
# this part with that of a new document.

resource "vault_jwt_auth_backend" "dagu_server_c82337af" {
  namespace          = "admin/plant"
  path               = "dagu/osaka"
  type               = "jwt"
  bound_issuer       = "https://dagu.osaka.example.com:8443/oidc"
  jwt_supported_algs = ["RS256"]
  jwt_validation_pubkeys = [
    "-----BEGIN PUBLIC KEY-----\nMIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAs65LLk4fVkBgtNC8AKFC\njxL/nywPd5W9rHGypKSxQaDFPbW9/Zmv1dt8Fu5iSRcJYBS2RWB2+oGZ8bVOi4fR\ng/bLhF6UJn68zzwDo+rsOiQjjbAeXrMzhAU7q4M7/DWdolFb9gm6pNGrpdbP/839\nbLX9r54RPM+P75OhBST+Z/fNZeq94ipZw8W4Fp3ULw/gZBftuf9ux8SMjH8YqZ8G\nB2MxrIqLmuS6x7P9XQ/GJjdUQZSK3lLt9+EsPR6elpn0LLqER5QJTMeloYuxrTUI\nrqgojEVWaNW1o4E+H/X77k+8RYgA6o18oaEAQ2AOC7CZjvx7SmAT1tj0DLSDg6V/\nsQIDAQAB\n-----END PUBLIC KEY-----",
    "-----BEGIN PUBLIC KEY-----\nMIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAlsD66Z/icGZCgGiWPujR\n68mkneb1ui2EIIC5bw6iHn1jGzc4UXck+7RlZDvf0GRHc9rMYRjrU3ytMS4ssLl8\nTKsb0RBAKl1s4YhxuQyOKP4VUohOeg31ofrU78ZG4l/MDEr20KvXLFBdWU+jplEf\ncxr1NY23JAo1S/5SoYshwhe9d3bIkpz3bI8opOroZps42OVL1mjHbg6wEkQRGgF6\nXar43xENKZOBBHQiCjPqePT5SifE/E/Ry7rNPqIRfl1AFqGXEuT5hUuPbJMK9Wad\nasMqkbutswRPShTLyV0lJDUTCRxeaLGwC9VGfGrFJUupAkGiiafk2VSmbJRred92\nkQIDAQAB\n-----END PUBLIC KEY-----",
  ]
}

# Per DAG: the role trusts its sub. To let another DAG use this role, add the
# sub of that DAG to the list.
#
# Check first that the mount has no role of this name. Terraform takes over a
# role that exists: the role keeps its policies, and trusts this sub instead of
# its own.

resource "vault_jwt_auth_backend_role" "dagu_nightly_backup_c4941be9" {
  namespace       = "admin/plant"
  backend         = "dagu/osaka"
  role_name       = "nightly-backup"
  role_type       = "jwt"
  user_claim      = "sub"
  bound_audiences = ["vault"]
  bound_claims = {
    iss = "https://dagu.osaka.example.com:8443/oidc"
    sub = join(",", [
      "server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:ops:dag:etl/nightly-backup",
    ])
  }

  # Remove this line when another configuration holds the part per server.
  depends_on = [vault_jwt_auth_backend.dagu_server_c82337af]
}
