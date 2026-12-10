package region

import (
	"net"
	"net/url"
	"regexp"
	"strings"
)

// HostOf returns the host in an endpoint written as a URL ("https://x/v1"),
// host:port ("x:4317") or a gRPC target ("dns:///x:4317"). It returns ""
// when there is none.
func HostOf(endpoint string) string {
	s := strings.TrimSpace(endpoint)
	if s == "" {
		return ""
	}
	s = strings.TrimPrefix(s, "dns:///")
	s = strings.TrimPrefix(s, "jdbc:")
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return ""
		}
		return strings.ToLower(u.Hostname())
	}
	s, _, _ = strings.Cut(s, "/")
	if h, _, err := net.SplitHostPort(s); err == nil {
		return strings.ToLower(h)
	}
	return strings.ToLower(s)
}

// InCluster reports whether host is a Kubernetes service name: a bare
// name, anything under .svc or .cluster.local, or "service.namespace"
// where isNamespace knows the namespace. A two-label host in a namespace
// the manifests don't mention is treated as external, so a public domain
// is never mistaken for a service.
func InCluster(host string, isNamespace func(string) bool) bool {
	if host == "" || net.ParseIP(host) != nil {
		return false
	}
	if strings.HasSuffix(host, ".svc") || strings.HasSuffix(host, ".cluster.local") {
		return true
	}
	name, ns, ok := strings.Cut(host, ".")
	if !ok {
		return true
	}
	return name != "" && !strings.Contains(ns, ".") && isNamespace != nil && isNamespace(ns)
}

var (
	awsRegion = regexp.MustCompile(`^(?:[a-z0-9]+-)?([a-z]{2}(?:-gov)?-[a-z]+-\d)$`)
	gcpPrefix = regexp.MustCompile(`^([a-z]+-[a-z]+\d+)-[a-z0-9-]+$`)
)

// Host places a host from its name alone: an AWS or Google Cloud regional
// endpoint, or a SaaS endpoint Bonded knows. why says how it was placed.
func Host(host string) (loc Location, why string, ok bool) {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if strings.HasSuffix(host, ".amazonaws.com") || strings.HasSuffix(host, ".amazonaws.com.cn") {
		// From the right: a bucket name on the left can look like a region.
		labels := strings.Split(host, ".")
		for i := len(labels) - 1; i >= 0; i-- {
			if m := awsRegion.FindStringSubmatch(labels[i]); m != nil {
				l, _ := Cloud("aws", m[1])
				return l, "AWS regional endpoint", true
			}
		}
		return Location{}, "", false
	}
	if strings.HasSuffix(host, ".googleapis.com") {
		first, _, _ := strings.Cut(host, ".")
		if m := gcpPrefix.FindStringSubmatch(first); m != nil {
			if _, known := countries["gcp"][m[1]]; known {
				l, _ := Cloud("gcp", m[1])
				return l, "Google Cloud regional endpoint", true
			}
		}
		return Location{}, "", false
	}
	// <region>-<n>.in.applicationinsights.azure.com, from a connection
	// string's IngestionEndpoint.
	if strings.HasSuffix(host, ".applicationinsights.azure.com") {
		first, _, _ := strings.Cut(host, ".")
		r := strings.TrimRight(strings.TrimRight(first, "0123456789"), "-")
		if _, known := countries["azure"][r]; known {
			l, _ := Cloud("azure", r)
			return l, "Azure Monitor regional endpoint", true
		}
		return Location{}, "", false
	}
	if strings.HasSuffix(host, ".snowflakecomputing.com") {
		if l, ok := snowflake(host); ok {
			return l, "Snowflake account URL", true
		}
		return Location{}, "", false
	}
	if l, ok := saasHost(host); ok {
		return l, "known SaaS endpoint", true
	}
	return Location{}, "", false
}

// saas maps hosts, and the domains under them, to where the service keeps
// the data it receives. The longest match wins, so a regional subdomain
// beats its parent.
var saas = map[string]Location{
	"api.openai.com":             {Country: "US"},
	"api.anthropic.com":          {Country: "US"},
	"api.cohere.com":             {Country: "US"},
	"api.cohere.ai":              {Country: "US"},
	"api.mistral.ai":             {Country: "EU"},
	"datadoghq.com":              {Country: "US"},
	"us3.datadoghq.com":          {Country: "US"},
	"us5.datadoghq.com":          {Country: "US"},
	"ap1.datadoghq.com":          {Country: "JP"},
	"datadoghq.eu":               {Country: "EU"},
	"api.honeycomb.io":           {Country: "US"},
	"api.eu1.honeycomb.io":       {Country: "EU"},
	"cloud.langfuse.com":         {Country: "EU"},
	"us.cloud.langfuse.com":      {Country: "US"},
	"ingest.sentry.io":           {Country: "US"},
	"ingest.us.sentry.io":        {Country: "US"},
	"ingest.de.sentry.io":        {Country: "DE"},
	"otlp.nr-data.net":           {Country: "US"},
	"otlp.eu01.nr-data.net":      {Country: "EU"},
	"smith.langchain.com":        {Country: "US"},
	"eu.smith.langchain.com":     {Country: "EU"},
	"eu.api.smith.langchain.com": {Country: "EU"},
}

func saasHost(host string) (Location, bool) {
	best, found := "", false
	var loc Location
	for h, l := range saas {
		if (host == h || strings.HasSuffix(host, "."+h)) && len(h) > len(best) {
			best, loc, found = h, l, true
		}
	}
	return loc, found
}

// snowflake reads the region in an account locator URL:
// <locator>.<region>[.<cloud>][.privatelink].snowflakecomputing.com.
// Snowflake writes Azure regions with hyphens (uk-south) where Azure
// doesn't (uksouth). An org-account URL (<org>-<account>) has no region.
func snowflake(host string) (Location, bool) {
	labels := strings.Split(strings.TrimSuffix(host, ".snowflakecomputing.com"), ".")
	if n := len(labels); n > 0 && labels[n-1] == "privatelink" {
		labels = labels[:n-1]
	}
	switch len(labels) {
	case 2: // locator.region: the AWS regions that need no cloud suffix
		if m := awsRegion.FindStringSubmatch(labels[1]); m != nil && m[0] == m[1] {
			l, err := Cloud("aws", labels[1])
			return l, err == nil
		}
	case 3:
		r := labels[1]
		switch labels[2] {
		case "aws", "gcp":
			l, err := Cloud(labels[2], r)
			return l, err == nil
		case "azure":
			l, err := Cloud("azure", strings.ReplaceAll(r, "-", ""))
			return l, err == nil
		}
	}
	return Location{}, false
}
