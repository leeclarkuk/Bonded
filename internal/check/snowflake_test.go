package check

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/leeclarkuk/Bonded/internal/load"
)

func TestSnowflake(t *testing.T) {
	rep := runOn(t, "../../testdata/snowflake")
	want := []string{
		"Egress Snowflake region PUBLIC.AWS_EU_WEST_1",
		"Egress acme-dr-us.snowflakecomputing.com",
		"Egress gcs://partner-drop",
	}
	if got := tos(rep); !reflect.DeepEqual(got, want) {
		t.Fatalf("findings = %v\nwant %v", got, want)
	}
	if len(rep.Warnings) != 0 {
		t.Errorf("warnings = %v", rep.Warnings)
	}
}

// sfRun is a boundary over namespace app with acme-prod placed in
// London, a workload that connects to acme-prod, and tf as main.tf.
func sfRun(t *testing.T, env, tf string) *Report {
	t.Helper()
	dir := t.TempDir()
	if env == "" {
		env = "{name: SNOWFLAKE_ACCOUNT, value: ACME-PROD}"
	}
	k8s := "apiVersion: bonded.dev/v1alpha1\nkind: DataBoundary\nmetadata: {name: b, namespace: app}\n" +
		"spec:\n  regions: [GB]\n  cluster: {region: aws/eu-west-2}\n  endpoints: [{host: acme-prod.snowflakecomputing.com, region: aws/eu-west-2}]\n---\n" +
		app("a", env, "")
	for name, body := range map[string]string{"m.yaml": k8s, "main.tf": "provider \"snowflake\" {\n  organization_name = \"ACME\"\n  account_name = \"PROD\"\n}\n" + tf} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	in, err := load.Files([]string{dir}, "default")
	if err != nil {
		t.Fatal(err)
	}
	return pathsOnly(Run(in))
}

func TestSnowflakeRules(t *testing.T) {
	us := `resource "snowflake_account" "us" {
  name   = "US"
  region = "AWS_US_EAST_1"
}
`
	for _, c := range []struct {
		name, env, tf string
		want          []string
	}{
		{"failover group", "", us + `resource "snowflake_failover_group" "g" {
  object_types     = ["DATABASES"]
  allowed_accounts = ["ACME.US"]
}`, []string{"Egress acme-us.snowflakecomputing.com"}},
		{"accounts not known", "", `variable "targets" {}
resource "snowflake_failover_group" "g" {
  object_types     = ["DATABASES"]
  allowed_accounts = var.targets
}`, []string{"Unresolved snowflake_failover_group.g allowed_accounts"}},
		{"object types not known", "", us + `resource "snowflake_replication_group" "g" {
  object_types     = snowflake_account.us.types
  allowed_accounts = ["ACME.US"]
}`, []string{"Egress acme-us.snowflakecomputing.com"}},
		{"account placed by name only", "", `resource "snowflake_share" "s" {
  name     = "S"
  accounts = ["ACME.PARTNER"]
}`, []string{"Unresolved acme-partner.snowflakecomputing.com"}},
		{"dynamic replication", "", us + `locals { targets = ["ACME.US"] }
resource "snowflake_database" "d" {
  name = "D"
  replication {
    dynamic "enable_to_account" {
      for_each = local.targets
      content { account_identifier = enable_to_account.value }
    }
  }
}`, []string{"Egress acme-us.snowflakecomputing.com"}},
		{"dynamic replication not known", "", `resource "snowflake_database" "d" {
  name = "D"
  replication {
    dynamic "enable_to_account" {
      for_each = snowflake_account.x.names
      content { account_identifier = enable_to_account.value }
    }
  }
}`, []string{"Unresolved snowflake_database.d replication account"}},
		{"secondary database in the US", "", us + `provider "snowflake" {
  alias             = "us"
  organization_name = "ACME"
  account_name      = "US"
}
resource "snowflake_secondary_database" "d" {
  provider      = snowflake.us
  name          = "D"
  as_replica_of = "\"ACME\".\"PROD\".\"${snowflake_database.d.name}\""
}`, []string{"Egress acme-us.snowflakecomputing.com"}},
		{"account in the creator's region", "", `provider "snowflake" {
  alias             = "dr"
  organization_name = "ACME"
  account_name      = "DR"
}
resource "snowflake_account" "dr" { name = "DR" }
resource "snowflake_secondary_database" "d" {
  provider      = snowflake.dr
  name          = "D"
  as_replica_of = "ACME.PROD.D"
}`, nil},
		{"stage bucket unknown", "", `resource "snowflake_stage_external_s3" "s" { url = "s3://somewhere/" }`, []string{"Unresolved s3://somewhere"}},
		{"stage access point", "", `resource "snowflake_stage_external_s3" "s" {
  url                  = "s3://somewhere/"
  aws_access_point_arn = "arn:aws:s3:us-east-1:111122223333:accesspoint/x"
}`, []string{"Egress s3://somewhere"}},
		{"Azure stage in the UK", "", `resource "azurerm_storage_account" "a" {
  name     = "acmedocs"
  location = "UK South"
}
resource "snowflake_stage_external_azure" "s" { url = "azure://acmedocs.blob.core.windows.net/docs" }`, nil},
		{"Azure stage not in the Terraform", "", `resource "snowflake_stage_external_azure" "s" { url = "azure://acmedocs.blob.core.windows.net/docs" }`,
			[]string{"Unresolved acmedocs.blob.core.windows.net"}},
		{"internal stage", "", `resource "snowflake_stage" "s" { name = "S" }`, nil},
		{"listing manifest in a stage", "", `resource "snowflake_listing" "l" {
  share = "S"
  manifest {
    from_stage { stage = "M" }
  }
}`, []string{"Unresolved snowflake_listing.l manifest"}},
		{"listing to an account", "", us + `resource "snowflake_listing" "l" {
  share = "S"
  manifest {
    from_string = "targets:\n  accounts: [ACME.US]\n"
  }
}`, []string{"Egress acme-us.snowflakecomputing.com"}},
		{"a connection URL", `{name: SNOWFLAKE_ACCOUNT, value: ""}, {name: DSN, value: "snowflake://acme_prod.privatelink.snowflakecomputing.com/db"}`, us + `resource "snowflake_failover_group" "g" {
  object_types     = ["DATABASES"]
  allowed_accounts = ["ACME.US"]
}`, []string{"Egress acme-us.snowflakecomputing.com"}},
		{"account from a Secret", `{name: SNOWFLAKE_ACCOUNT, valueFrom: {secretKeyRef: {name: s, key: k}}}`, "",
			[]string{"Unresolved env SNOWFLAKE_ACCOUNT in Deployment/app/a"}},
	} {
		if got := tos(sfRun(t, c.env, c.tf)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: findings = %v, want %v", c.name, got, c.want)
		}
	}
}
