terraform {
  required_providers {
    snowflake = {
      source  = "snowflakedb/snowflake"
      version = "2.25.0"
    }
  }
}

variable "organization" {
  type    = string
  default = "ACME"
}

locals {
  dr_us = "${var.organization}.DR_US"
}

provider "snowflake" {
  organization_name = var.organization
  account_name      = "PROD"
  preview_features_enabled = [
    "snowflake_failover_group_resource",
    "snowflake_replication_group_resource",
    "snowflake_share_resource",
  ]
}

provider "snowflake" {
  alias             = "orgadmin"
  organization_name = var.organization
  account_name      = "ADMIN"
}

provider "snowflake" {
  alias             = "dr_london"
  organization_name = var.organization
  account_name      = "DR_LONDON"
}

# Disaster recovery accounts, one in London and one in the US.
resource "snowflake_account" "dr_london" {
  provider             = snowflake.orgadmin
  name                 = "DR_LONDON"
  region               = "AWS_EU_WEST_2"
  edition              = "BUSINESS_CRITICAL"
  admin_name           = "admin"
  admin_rsa_public_key = "MIIBIjANBgkq"
  email                = "platform@example.com"
  grace_period_in_days = 7
}

resource "snowflake_account" "dr_us" {
  provider             = snowflake.orgadmin
  name                 = "DR_US"
  region               = "AWS_US_EAST_1"
  edition              = "BUSINESS_CRITICAL"
  admin_name           = "admin"
  admin_rsa_public_key = "MIIBIjANBgkq"
  email                = "platform@example.com"
  grace_period_in_days = 7
}

resource "snowflake_database" "docs" {
  name = "DOCS"
  replication {
    enable_to_account {
      account_identifier = local.dr_us
      with_failover      = true
    }
  }
}

resource "snowflake_failover_group" "dr" {
  name              = "DR"
  object_types      = ["DATABASES", "ROLES"]
  allowed_accounts  = ["\"ACME\".\"DR_LONDON\""]
  allowed_databases = [snowflake_database.docs.fully_qualified_name]
}

# Roles and users carry no data, wherever they go.
resource "snowflake_replication_group" "identity" {
  name             = "IDENTITY"
  object_types     = ["ROLES", "USERS"]
  allowed_accounts = ["ACME.PARTNER"]
}

resource "snowflake_secondary_database" "docs" {
  provider      = snowflake.dr_london
  name          = "DOCS"
  as_replica_of = "ACME.PROD.${snowflake_database.docs.name}"
}

resource "snowflake_stage_external_s3" "exports" {
  name     = "EXPORTS"
  database = snowflake_database.docs.name
  schema   = "PUBLIC"
  url      = "s3://acme-exports/docs/"
}

resource "snowflake_stage_external_gcs" "partner" {
  name                = "PARTNER"
  database            = snowflake_database.docs.name
  schema              = "PUBLIC"
  url                 = "gcs://partner-drop/in/"
  storage_integration = "PARTNER_GCS"
}

resource "snowflake_external_volume" "iceberg" {
  name = "ICEBERG"
  storage_location {
    storage_location_name        = "london"
    storage_provider             = "S3"
    storage_base_url             = "s3://acme-iceberg/"
    storage_aws_role_arn         = "arn:aws:iam::111122223333:role/iceberg"
    storage_aws_access_point_arn = "arn:aws:s3:eu-west-2:111122223333:accesspoint/iceberg"
  }
}

resource "snowflake_share" "partner" {
  name     = "PARTNER"
  accounts = ["ACME.DR_LONDON"]
}

# A listing fulfilled in Dublin, which Snowflake does by replicating the
# shared data there.
resource "snowflake_listing" "docs" {
  name  = "DOCS"
  share = snowflake_share.partner.fully_qualified_name
  manifest {
    from_string = <<-EOT
      title: Document catalogue
      subtitle: Documents
      description: Documents for partners
      listing_terms:
        type: OFFLINE
      targets:
        regions: ["PUBLIC.AWS_EU_WEST_1"]
    EOT
  }
}
