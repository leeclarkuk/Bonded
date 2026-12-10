package terraform

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func write(t *testing.T, files map[string]string) []string {
	t.Helper()
	dir := t.TempDir()
	var out []string
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func TestValues(t *testing.T) {
	ms, err := Load(write(t, map[string]string{
		"main.tf": `
variable "org" { default = "ACME" }
variable "region" { default = "eu-west-2" }
variable "secret" {}
locals {
  dr    = "${local.org}.DR"
  org   = upper(var.org)
  accts = [local.dr, "${var.org}.TWO"]
}
provider "snowflake" {
  alias        = "dr"
  account_name = var.secret
}
resource "snowflake_failover_group" "g" {
  provider         = snowflake.dr
  allowed_accounts = [local.dr, snowflake_account.x.name, var.secret]
  object_types     = local.accts
  comment          = "in ${var.region}"
  primary          = "${local.dr}.${snowflake_database.d.name}"
  dynamic "replication" {
    for_each = local.accts
    content { to = replication.value }
  }
  dynamic "unknown" {
    for_each = snowflake_account.x.names
    content { to = unknown.value }
  }
  replication { to = "static" }
}
`,
		"terraform.tfvars": `region = "uk-south"`,
		"prod.auto.tfvars": `org = "beta"`,
		"ignored.tfvars":   `org = "nope"`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 1 || len(ms[0].Providers) != 1 || len(ms[0].Resources) != 1 {
		t.Fatalf("modules = %+v", ms)
	}
	p, r := ms[0].Providers[0], ms[0].Resources[0]
	if p.Name != "dr" || r.Address() != "snowflake_failover_group.g" || r.Ref("provider") != "snowflake.dr" {
		t.Errorf("provider %q, address %q, ref %q", p.Name, r.Address(), r.Ref("provider"))
	}
	if _, ok := p.Str("account_name"); ok {
		t.Error("a variable with no default is unknown")
	}
	if got, ok := r.Str("comment"); !ok || got != "in uk-south" {
		t.Errorf("comment = %q, %v: terraform.tfvars should set region", got, ok)
	}
	if got, ok := r.Strs("allowed_accounts"); ok || !reflect.DeepEqual(got, []string{"BETA.DR"}) {
		t.Errorf("allowed_accounts = %v, %v: want the known element and incomplete", got, ok)
	}
	if got, ok := r.Strs("object_types"); !ok || !reflect.DeepEqual(got, []string{"BETA.DR", "beta.TWO"}) {
		t.Errorf("object_types = %v, %v", got, ok)
	}
	if got, ok := r.Prefix("primary"); ok || got != "BETA.DR." {
		t.Errorf("primary prefix = %q, %v", got, ok)
	}
	reps, ok := r.Blocks("replication")
	var tos []string
	for _, b := range reps {
		s, _ := b.Str("to")
		tos = append(tos, s)
	}
	if !ok || !reflect.DeepEqual(tos, []string{"BETA.DR", "beta.TWO", "static"}) {
		t.Errorf("replication blocks = %v, %v", tos, ok)
	}
	if bs, ok := r.Blocks("unknown"); ok || len(bs) != 0 {
		t.Errorf("a dynamic block over an unknown for_each = %d blocks, complete %v", len(bs), ok)
	}
	if !r.Has("comment") || r.Has("nothing") {
		t.Error("Has")
	}
}

func TestModulesByDirectory(t *testing.T) {
	a := write(t, map[string]string{"a.tf": `resource "x" "one" {}`})
	b := write(t, map[string]string{"b.tf": `resource "x" "two" {}`})
	ms, err := Load(append(a, b...))
	if err != nil || len(ms) != 2 {
		t.Fatalf("modules = %d, %v", len(ms), err)
	}
	if _, err := Load(write(t, map[string]string{"bad.tf": `resource "x" {`})); err == nil {
		t.Error("a syntax error should fail")
	}
}

// As in Terraform, *.auto.tfvars files come after terraform.tfvars, so
// they win.
func TestTfvarsOrder(t *testing.T) {
	ms, err := Load(write(t, map[string]string{
		"main.tf":          `variable "v" {}` + "\n" + `resource "x" "y" { v = var.v }`,
		"a.auto.tfvars":    `v = "auto"`,
		"terraform.tfvars": `v = "base"`,
		"z.auto.tfvars":    `v = "last"`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := ms[0].Resources[0].Str("v"); got != "last" {
		t.Errorf("v = %q, want the last auto.tfvars", got)
	}
}
