# VAULT_ADDR must already name the Vault of the role. The CLI sends your token
# there, so set it only to a Vault that you know.
#
# The role trusts one sub of one Dagu server. A new role gets no policy but
# the default one. Add token_policies separately.
#
# The auth mount serves this server alone: its configuration is replaced.
#
# This document holds the keys that the server publishes now. After a key
# rotation, use a new one.
#
# The Dagu server and its workers are one trust domain: whoever can write DAGs
# on this server can get a token for any of its DAGs, also when every run goes
# to workers. To separate teams, use separate Dagu servers.
#
# A role that already trusts this sub keeps its claims and its policies.
(
set -e
address='https://vault.example.com:8200'
if [ "${VAULT_ADDR%/}" != "$address" ]; then
  echo "The role is in the Vault at $address, and VAULT_ADDR is ${VAULT_ADDR:-not set}." >&2
  exit 1
fi
export VAULT_ADDR
unset VAULT_AGENT_ADDR VAULT_FORMAT
unset VAULT_NAMESPACE
exists_with() {
  if found=$(vault read -field="$2" "$1" 2>&1); then
    [ "$found" != "$3" ] || return 0
    found="$1 exists with another $2: $found"
  else
    case $found in
    "No value found at "*) return 1 ;;
    esac
  fi
  echo "$found" >&2
  exit 1
}
role=auth/jwt/role/dagu
role_exists=
exists_with auth/jwt/config bound_issuer 'https://dagu.osaka.example.com:8443/oidc' || :
if exists_with "$role" bound_subject 'server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34'; then
  exists_with "$role" bound_audiences '[vault]'
  claims=$(vault read -field=bound_claims "$role")
  case $claims in
  *'iss:https://dagu.osaka.example.com:8443/oidc '* | *'iss:https://dagu.osaka.example.com:8443/oidc]'*) role_exists=1 ;;
  *)
    echo "$role exists with another issuer in its bound_claims: $claims" >&2
    exit 1
    ;;
  esac
fi
vault write auth/jwt/config - <<'EOF'
{
  "bound_issuer": "https://dagu.osaka.example.com:8443/oidc",
  "jwt_supported_algs": [
    "RS256"
  ],
  "jwt_validation_pubkeys": [
    "-----BEGIN PUBLIC KEY-----\nMIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAs65LLk4fVkBgtNC8AKFC\njxL/nywPd5W9rHGypKSxQaDFPbW9/Zmv1dt8Fu5iSRcJYBS2RWB2+oGZ8bVOi4fR\ng/bLhF6UJn68zzwDo+rsOiQjjbAeXrMzhAU7q4M7/DWdolFb9gm6pNGrpdbP/839\nbLX9r54RPM+P75OhBST+Z/fNZeq94ipZw8W4Fp3ULw/gZBftuf9ux8SMjH8YqZ8G\nB2MxrIqLmuS6x7P9XQ/GJjdUQZSK3lLt9+EsPR6elpn0LLqER5QJTMeloYuxrTUI\nrqgojEVWaNW1o4E+H/X77k+8RYgA6o18oaEAQ2AOC7CZjvx7SmAT1tj0DLSDg6V/\nsQIDAQAB\n-----END PUBLIC KEY-----",
    "-----BEGIN PUBLIC KEY-----\nMIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAlsD66Z/icGZCgGiWPujR\n68mkneb1ui2EIIC5bw6iHn1jGzc4UXck+7RlZDvf0GRHc9rMYRjrU3ytMS4ssLl8\nTKsb0RBAKl1s4YhxuQyOKP4VUohOeg31ofrU78ZG4l/MDEr20KvXLFBdWU+jplEf\ncxr1NY23JAo1S/5SoYshwhe9d3bIkpz3bI8opOroZps42OVL1mjHbg6wEkQRGgF6\nXar43xENKZOBBHQiCjPqePT5SifE/E/Ry7rNPqIRfl1AFqGXEuT5hUuPbJMK9Wad\nasMqkbutswRPShTLyV0lJDUTCRxeaLGwC9VGfGrFJUupAkGiiafk2VSmbJRred92\nkQIDAQAB\n-----END PUBLIC KEY-----"
  ]
}
EOF
if [ -n "$role_exists" ]; then
  echo "$role already trusts this sub, and is kept as it is." >&2
  exit
fi
vault write auth/jwt/role/dagu - <<'EOF'
{
  "role_type": "jwt",
  "bound_audiences": [
    "vault"
  ],
  "bound_subject": "server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34",
  "bound_claims": {
    "iss": "https://dagu.osaka.example.com:8443/oidc"
  },
  "user_claim": "sub"
}
EOF
)
