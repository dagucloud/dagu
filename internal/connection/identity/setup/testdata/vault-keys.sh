# This gives the auth mount the keys that the Dagu server publishes now, in
# place of all that it holds. No role changes.
#
# VAULT_ADDR must already name the Vault of the mount. The CLI sends your token
# there, so set it only to a Vault that you know.
(
set -e
address='https://vault.example.com:8200'
if [ "${VAULT_ADDR%/}" != "$address" ]; then
  echo "The identity is in the Vault at $address, and VAULT_ADDR is ${VAULT_ADDR:-not set}." >&2
  exit 1
fi
export VAULT_ADDR
unset VAULT_AGENT_ADDR VAULT_FORMAT
export VAULT_NAMESPACE=admin/plant
exists() {
  if found=$("$@" 2>&1); then
    return
  fi
  case $found in
  *'No value found at '*) return 1 ;;
  esac
  echo "$found" >&2
  exit 1
}

echo 'Once per server: the auth mount accepts the tokens of this Dagu server.' >&2
mount=dagu/osaka
if exists vault read "auth/$mount/config"; then
  found=$(vault read -field=bound_issuer "auth/$mount/config")
  if [ "$found" != 'https://dagu.osaka.example.com:8443/oidc' ]; then
    echo "The auth mount $mount serves another issuer: $found. Give the identity another mount." >&2
    exit 1
  fi
elif ! found=$(vault auth enable -path="$mount" jwt 2>&1); then
  case $found in
  *'path is already in use'*) ;;
  *)
    echo "$found" >&2
    exit 1
    ;;
  esac
fi
vault write "auth/$mount/config" - <<'EOF'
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
)
