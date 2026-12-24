# The provider accepts only tokens of one Dagu server, and the binding names
# one sub.
#
# The project of the pool needs the APIs iam.googleapis.com,
# cloudresourcemanager.googleapis.com, iamcredentials.googleapis.com, and
# sts.googleapis.com.
#
# Add the setup of another sub as a file of its own. Removing a block from
# this file destroys what it made.
#
# The Dagu server and its workers are one trust domain: whoever can write DAGs
# on this server can get a token for any of its DAGs, also when every run goes
# to workers. To separate teams, use separate Dagu servers.
#
# This document holds the keys that the server publishes now. After a key
# rotation, use a new one.

resource "google_iam_workload_identity_pool" "dagu_namespace_plant_8b34f3f0" {
  project                   = "123456789"
  workload_identity_pool_id = "dagu"
}

resource "google_iam_workload_identity_pool_provider" "dagu_namespace_plant_8b34f3f0" {
  project                            = "123456789"
  workload_identity_pool_id          = google_iam_workload_identity_pool.dagu_namespace_plant_8b34f3f0.workload_identity_pool_id
  workload_identity_pool_provider_id = "osaka"
  attribute_condition                = "assertion.sub == \"server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34\" || assertion.sub.startsWith(\"server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:\")"
  attribute_mapping = {
    "google.subject" = "assertion.sub"
  }

  oidc {
    issuer_uri        = "https://dagu.osaka.example.com:8443/oidc"
    allowed_audiences = ["https://iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/dagu/providers/osaka"]
    jwks_json         = "{\"keys\":[{\"kty\":\"RSA\",\"alg\":\"RS256\",\"use\":\"sig\",\"kid\":\"_wtOuQF4Tze1MWfcPITHgmCqeHIFl35gr9QaXUWfXeQ\",\"n\":\"s65LLk4fVkBgtNC8AKFCjxL_nywPd5W9rHGypKSxQaDFPbW9_Zmv1dt8Fu5iSRcJYBS2RWB2-oGZ8bVOi4fRg_bLhF6UJn68zzwDo-rsOiQjjbAeXrMzhAU7q4M7_DWdolFb9gm6pNGrpdbP_839bLX9r54RPM-P75OhBST-Z_fNZeq94ipZw8W4Fp3ULw_gZBftuf9ux8SMjH8YqZ8GB2MxrIqLmuS6x7P9XQ_GJjdUQZSK3lLt9-EsPR6elpn0LLqER5QJTMeloYuxrTUIrqgojEVWaNW1o4E-H_X77k-8RYgA6o18oaEAQ2AOC7CZjvx7SmAT1tj0DLSDg6V_sQ\",\"e\":\"AQAB\"},{\"kty\":\"RSA\",\"alg\":\"RS256\",\"use\":\"sig\",\"kid\":\"wBKzTRal8h5bJYyFZseFL_jEU0WvYmv05ec8or4N-og\",\"n\":\"lsD66Z_icGZCgGiWPujR68mkneb1ui2EIIC5bw6iHn1jGzc4UXck-7RlZDvf0GRHc9rMYRjrU3ytMS4ssLl8TKsb0RBAKl1s4YhxuQyOKP4VUohOeg31ofrU78ZG4l_MDEr20KvXLFBdWU-jplEfcxr1NY23JAo1S_5SoYshwhe9d3bIkpz3bI8opOroZps42OVL1mjHbg6wEkQRGgF6Xar43xENKZOBBHQiCjPqePT5SifE_E_Ry7rNPqIRfl1AFqGXEuT5hUuPbJMK9WadasMqkbutswRPShTLyV0lJDUTCRxeaLGwC9VGfGrFJUupAkGiiafk2VSmbJRred92kQ\",\"e\":\"AQAB\"}]}"
  }
}

variable "dagu_namespace_plant_8b34f3f0_role" {
  description = "Role that the DAG gets on the project, such as roles/bigquery.dataEditor."
  type        = string
}

resource "google_project_iam_member" "dagu_namespace_plant_8b34f3f0" {
  project = "example-plant"
  role    = var.dagu_namespace_plant_8b34f3f0_role
  member  = "principal://iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/dagu/subject/server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:plant"

  depends_on = [google_iam_workload_identity_pool_provider.dagu_namespace_plant_8b34f3f0]
}
