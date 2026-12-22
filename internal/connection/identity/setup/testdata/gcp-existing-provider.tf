# The provider accepts only tokens of one Dagu server, and the binding names
# one sub.
#
# The project of the pool needs the APIs iam.googleapis.com,
# cloudresourcemanager.googleapis.com, iamcredentials.googleapis.com, and
# sts.googleapis.com.

data "google_iam_workload_identity_pool_provider" "dagu" {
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
  }
}

variable "dagu_project" {
  description = "ID of the project on which the DAG gets the role."
  type        = string
}

variable "dagu_role" {
  description = "Role that the DAG gets on the project, such as roles/bigquery.dataEditor."
  type        = string
}

resource "google_project_iam_member" "dagu" {
  project = var.dagu_project
  role    = var.dagu_role
  member  = "principal://iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/dagu/subject/server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:plant"

  depends_on = [data.google_iam_workload_identity_pool_provider.dagu]
}
