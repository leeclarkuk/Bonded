provider "aws" {
  region = "eu-west-2"
}

resource "aws_s3_bucket" "exports" {
  bucket = "acme-exports"
}

resource "google_storage_bucket" "partner" {
  name     = "partner-drop"
  location = "US"
}
