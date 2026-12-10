package region

import (
	"fmt"
	"strings"
)

const snowflakeDomain = ".snowflakecomputing.com"

// SnowflakeRegion reads a Snowflake region ID, with or without its region
// group: AWS_EU_WEST_2, AZURE_UKSOUTH, GCP_EUROPE_WEST2 or
// PUBLIC.AWS_EU_WEST_2.
func SnowflakeRegion(id string) (Location, error) {
	if i := strings.LastIndex(id, "."); i >= 0 {
		id = id[i+1:]
	}
	cloud, rest, ok := strings.Cut(strings.ToLower(id), "_")
	if !ok || rest == "" {
		return Location{}, fmt.Errorf("%q is not a Snowflake region ID", id)
	}
	switch cloud {
	case "aws", "gcp":
		return Cloud(cloud, strings.ReplaceAll(rest, "_", "-"))
	case "azure":
		return Cloud(cloud, strings.ReplaceAll(rest, "_", ""))
	}
	return Location{}, fmt.Errorf("%q is not a Snowflake region ID", id)
}

// SnowflakeHost returns the host Bonded names a Snowflake account by.
// An org-account URL is lower case, with underscores written as hyphens
// and the privatelink label dropped, so every way of writing it names the
// same account.
func SnowflakeHost(host string) string {
	host = strings.ToLower(host)
	if !strings.HasSuffix(host, snowflakeDomain) {
		return host
	}
	labels := strings.Split(strings.TrimSuffix(host, snowflakeDomain), ".")
	if len(labels) == 2 && labels[1] == "privatelink" {
		labels = labels[:1]
	}
	if len(labels) == 1 {
		labels[0] = strings.ReplaceAll(labels[0], "_", "-")
	}
	return strings.Join(labels, ".") + snowflakeDomain
}

// SnowflakeAccount returns the host for an account identifier:
// org.account as replication and sharing write it (each part may be
// quoted), org-account as connectors take it, or a locator with its
// region (xy12345.eu-west-2.aws). Parts after org.account, such as a
// database name, are ignored.
func SnowflakeAccount(ident string) (string, bool) {
	ident = strings.TrimSpace(strings.ReplaceAll(ident, `"`, ""))
	if ident == "" {
		return "", false
	}
	if strings.HasSuffix(strings.ToLower(ident), snowflakeDomain) {
		return SnowflakeHost(ident), true
	}
	parts := strings.Split(ident, ".")
	switch {
	case len(parts) == 1:
		return SnowflakeHost(ident + snowflakeDomain), true // org-account
	case strings.Contains(parts[1], "-"):
		// A locator and its region: names never have hyphens, regions do.
		return SnowflakeHost(ident + snowflakeDomain), true
	}
	if parts[0] == "" || parts[1] == "" {
		return "", false
	}
	return SnowflakeHost(parts[0] + "-" + parts[1] + snowflakeDomain), true
}
