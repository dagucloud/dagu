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
# This document holds no keys, since the provider exists. After a key rotation,
# update the keys of the provider: with a new script of this setup, or with a
# new one of the document that made the provider. Until then, the provider
# trusts the old keys, also a leaked one.

data "google_iam_workload_identity_pool_provider" "dagu_namespace_plant_f24ae2a5" {
  project                            = "123456789"
  workload_identity_pool_id          = "dagu"
  workload_identity_pool_provider_id = "osaka"

  lifecycle {
    postcondition {
      condition     = self.oidc[0].issuer_uri == "https://dagu.osaka.example.com:8443/oidc"
      error_message = "The provider trusts another issuer."
    }
    postcondition {
      condition     = contains(self.oidc[0].allowed_audiences, "https://iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/dagu/providers/osaka")
      error_message = "The provider does not allow the audience of this trust."
    }
    postcondition {
      condition     = self.attribute_condition == "assertion.sub == \"server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34\" || assertion.sub.startsWith(\"server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:\")" && self.attribute_mapping["google.subject"] == "assertion.sub"
      error_message = "The provider has another attribute condition or mapping than Dagu's setup, and may accept the sub from another server."
    }
  }
}

variable "dagu_namespace_plant_f24ae2a5_project" {
  description = "ID of the project on which the DAG gets the role."
  type        = string
}

variable "dagu_namespace_plant_f24ae2a5_role" {
  description = "Role that the DAG gets on the project, such as roles/bigquery.dataEditor."
  type        = string
}

resource "google_project_iam_member" "dagu_namespace_plant_f24ae2a5" {
  project = var.dagu_namespace_plant_f24ae2a5_project
  role    = var.dagu_namespace_plant_f24ae2a5_role
  member  = "principal://iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/dagu/subject/server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:plant"

  depends_on = [data.google_iam_workload_identity_pool_provider.dagu_namespace_plant_f24ae2a5]
}
