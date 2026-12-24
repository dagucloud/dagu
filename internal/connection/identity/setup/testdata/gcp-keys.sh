# This gives the pool provider the keys that the Dagu server publishes now, in
# place of all that it holds. It changes nothing else. Run it in a Unix shell. On
# Windows, that is WSL.
(
set -e
exists() {
  if found=$("$@" 2>&1); then
    return
  fi
  case $found in
  *NOT_FOUND*) return 1 ;;
  esac
  echo "$found" >&2
  exit 1
}
keys=$(mktemp)
trap 'rm -f "$keys"' EXIT
cat >"$keys" <<'EOF'
{
  "keys": [
    {
      "kty": "RSA",
      "alg": "RS256",
      "use": "sig",
      "kid": "_wtOuQF4Tze1MWfcPITHgmCqeHIFl35gr9QaXUWfXeQ",
      "n": "s65LLk4fVkBgtNC8AKFCjxL_nywPd5W9rHGypKSxQaDFPbW9_Zmv1dt8Fu5iSRcJYBS2RWB2-oGZ8bVOi4fRg_bLhF6UJn68zzwDo-rsOiQjjbAeXrMzhAU7q4M7_DWdolFb9gm6pNGrpdbP_839bLX9r54RPM-P75OhBST-Z_fNZeq94ipZw8W4Fp3ULw_gZBftuf9ux8SMjH8YqZ8GB2MxrIqLmuS6x7P9XQ_GJjdUQZSK3lLt9-EsPR6elpn0LLqER5QJTMeloYuxrTUIrqgojEVWaNW1o4E-H_X77k-8RYgA6o18oaEAQ2AOC7CZjvx7SmAT1tj0DLSDg6V_sQ",
      "e": "AQAB"
    },
    {
      "kty": "RSA",
      "alg": "RS256",
      "use": "sig",
      "kid": "wBKzTRal8h5bJYyFZseFL_jEU0WvYmv05ec8or4N-og",
      "n": "lsD66Z_icGZCgGiWPujR68mkneb1ui2EIIC5bw6iHn1jGzc4UXck-7RlZDvf0GRHc9rMYRjrU3ytMS4ssLl8TKsb0RBAKl1s4YhxuQyOKP4VUohOeg31ofrU78ZG4l_MDEr20KvXLFBdWU-jplEfcxr1NY23JAo1S_5SoYshwhe9d3bIkpz3bI8opOroZps42OVL1mjHbg6wEkQRGgF6Xar43xENKZOBBHQiCjPqePT5SifE_E_Ry7rNPqIRfl1AFqGXEuT5hUuPbJMK9WadasMqkbutswRPShTLyV0lJDUTCRxeaLGwC9VGfGrFJUupAkGiiafk2VSmbJRred92kQ",
      "e": "AQAB"
    }
  ]
}
EOF

provider=projects/123456789/locations/global/workloadIdentityPools/dagu/providers/osaka
check_issuer() {
  found=$(gcloud iam workload-identity-pools providers describe "$provider" \
    --format='value(oidc.issuerUri)')
  if [ "$found" != 'https://dagu.osaka.example.com:8443/oidc' ]; then
    echo "The provider trusts another issuer: $found" >&2
    exit 1
  fi
}

if ! exists gcloud iam workload-identity-pools providers describe "$provider"; then
  echo "There is no pool provider $provider to give keys to. The setup of a DAG makes it." >&2
  exit 1
fi
check_issuer
echo "Replacing all keys of $provider with those that this Dagu server publishes now." >&2
gcloud iam workload-identity-pools providers update-oidc "$provider" --jwk-json-path="$keys"
echo "The pool provider trusts only the keys that this Dagu server publishes now." >&2
)
