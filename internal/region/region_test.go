package region

import "testing"

func TestParse(t *testing.T) {
	for in, want := range map[string]Location{
		"aws/eu-west-2":    {Region: "aws/eu-west-2", Country: "GB"},
		"azure/uksouth":    {Region: "azure/uksouth", Country: "GB"},
		"gcp/europe-west2": {Region: "gcp/europe-west2", Country: "GB"},
		"aws/eu-west-9":    {Region: "aws/eu-west-9"}, // unknown region: no country
		"GB":               {Country: "GB"},
	} {
		got, err := Parse(in)
		if err != nil || got != want {
			t.Errorf("Parse(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "gb", "london", "ibm/eu-gb", "aws/", "GBR"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) should fail", bad)
		}
	}
}

func TestBoundary(t *testing.T) {
	b, err := NewBoundary([]string{"GB", "aws/eu-west-1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		loc  Location
		want bool
	}{
		{Location{Region: "aws/eu-west-2", Country: "GB"}, true},
		{Location{Region: "azure/ukwest", Country: "GB"}, true},
		{Location{Region: "aws/eu-west-1", Country: "IE"}, true}, // listed by name
		{Location{Region: "aws/us-east-1", Country: "US"}, false},
		{Location{Country: "EU"}, false},
		{Location{Region: "aws/eu-west-9"}, false},
		{Location{}, false},
	} {
		if got := b.Contains(c.loc); got != c.want {
			t.Errorf("Contains(%v) = %v, want %v", c.loc, got, c.want)
		}
	}
	if _, err := NewBoundary(nil); err == nil {
		t.Error("an empty boundary should fail")
	}
}

func TestHostOf(t *testing.T) {
	for in, want := range map[string]string{
		"https://API.example.com:443/v1":            "api.example.com",
		"otel-collector:4317":                       "otel-collector",
		"dns:///otel.observability:4317":            "otel.observability",
		"api.example.com/v1/traces":                 "api.example.com",
		"api.example.com":                           "api.example.com",
		"jdbc:postgresql://db.example.com:5432/rag": "db.example.com",
		"  ": "",
	} {
		if got := HostOf(in); got != want {
			t.Errorf("HostOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInCluster(t *testing.T) {
	ns := func(n string) bool { return n == "observability" }
	for host, want := range map[string]bool{
		"otel-collector":                       true,
		"otel.observability":                   true,
		"otel.observability.svc":               true,
		"otel.observability.svc.cluster.local": true,
		"honeycomb.tech":                       false, // not a namespace in the manifests
		"otel.svc.example.com":                 false,
		"10.0.0.1":                             false,
		"api.openai.com":                       false,
	} {
		if got := InCluster(host, ns); got != want {
			t.Errorf("InCluster(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestHost(t *testing.T) {
	for host, want := range map[string]Location{
		"bedrock-runtime.eu-west-2.amazonaws.com":                  {Region: "aws/eu-west-2", Country: "GB"},
		"s3.us-east-1.amazonaws.com":                               {Region: "aws/us-east-1", Country: "US"},
		"s3-eu-west-1.amazonaws.com":                               {Region: "aws/eu-west-1", Country: "IE"},
		"logs-us-east-1.s3.eu-west-2.amazonaws.com":                {Region: "aws/eu-west-2", Country: "GB"},
		"europe-west2-aiplatform.googleapis.com":                   {Region: "gcp/europe-west2", Country: "GB"},
		"api.openai.com":                                           {Country: "US"},
		"api.eu1.honeycomb.io":                                     {Country: "EU"},
		"api.honeycomb.io":                                         {Country: "US"},
		"trace.agent.datadoghq.eu":                                 {Country: "EU"},
		"http-intake.logs.us5.datadoghq.com":                       {Country: "US"},
		"o123.ingest.de.sentry.io":                                 {Country: "DE"},
		"xy12345.eu-west-2.aws.snowflakecomputing.com":             {Region: "aws/eu-west-2", Country: "GB"},
		"xy12345.uk-south.azure.snowflakecomputing.com":            {Region: "azure/uksouth", Country: "GB"},
		"xy12345.europe-west2.gcp.snowflakecomputing.com":          {Region: "gcp/europe-west2", Country: "GB"},
		"xy12345.eu-west-1.snowflakecomputing.com":                 {Region: "aws/eu-west-1", Country: "IE"},
		"xy12345.us-east-2.aws.privatelink.snowflakecomputing.com": {Region: "aws/us-east-2", Country: "US"},
	} {
		got, _, ok := Host(host)
		if !ok || got != want {
			t.Errorf("Host(%q) = %v, %v; want %v", host, got, ok, want)
		}
	}
	for _, host := range []string{"s3.amazonaws.com", "aiplatform.googleapis.com", "llm.internal.example.co.uk", "my-openai.openai.azure.com",
		"acme-analytics.snowflakecomputing.com", "xy12345.snowflakecomputing.com"} {
		if l, _, ok := Host(host); ok {
			t.Errorf("Host(%q) = %v; want unplaced", host, l)
		}
	}
}

func TestBedrockModel(t *testing.T) {
	for _, c := range []struct {
		id         string
		loc        Location
		profile    bool
		unresolved bool
	}{
		{"anthropic.claude-sonnet-4-5-20250929-v1:0", Location{}, false, false},
		{"amazon.titan-embed-text-v2:0", Location{}, false, false},
		{"cohere.embed-english-v3", Location{}, false, false},
		{"eu.anthropic.claude-sonnet-4-5-20250929-v1:0", Location{Country: "EU"}, true, false},
		{"us-gov.anthropic.claude-3-5-sonnet-20240620-v1:0", Location{Country: "US"}, true, false},
		{"global.anthropic.claude-sonnet-4-5-20250929-v1:0", Location{Country: "GLOBAL"}, true, false},
		{"xx.anthropic.claude-sonnet-4-5-20250929-v1:0", Location{}, true, true},
		{"arn:aws:bedrock:eu-west-2::foundation-model/anthropic.claude-sonnet-4-5-20250929-v1:0", Location{}, false, false},
		{"arn:aws:bedrock:ap-southeast-2:111122223333:inference-profile/apac.anthropic.claude-sonnet-4-5-20250929-v1:0", Location{Country: "APAC"}, true, false},
		{"arn:aws:bedrock:eu-west-2:111122223333:application-inference-profile/abc123", Location{}, true, true},
	} {
		loc, profile, why := BedrockModel(c.id)
		if loc != c.loc || profile != c.profile || (why != "") != c.unresolved {
			t.Errorf("BedrockModel(%q) = %v, %v, %q", c.id, loc, profile, why)
		}
	}
	if s := (Location{Country: "GLOBAL"}).String(); s != "any region" {
		t.Errorf("global location prints as %q", s)
	}
}

func TestSnowflake(t *testing.T) {
	for id, want := range map[string]string{
		"AWS_EU_WEST_2":        "aws/eu-west-2 (GB)",
		"PUBLIC.AWS_US_EAST_1": "aws/us-east-1 (US)",
		"AZURE_UKSOUTH":        "azure/uksouth (GB)",
		"GCP_EUROPE_WEST2":     "gcp/europe-west2 (GB)",
	} {
		l, err := SnowflakeRegion(id)
		if err != nil || l.String() != want {
			t.Errorf("SnowflakeRegion(%q) = %v, %v; want %s", id, l, err, want)
		}
	}
	for _, bad := range []string{"", "EU_WEST_2", "AWS"} {
		if _, err := SnowflakeRegion(bad); err == nil {
			t.Errorf("SnowflakeRegion(%q) should fail", bad)
		}
	}
	for ident, want := range map[string]string{
		"ACME.PROD":             "acme-prod.snowflakecomputing.com",
		`"ACME"."DR_LONDON"`:    "acme-dr-london.snowflakecomputing.com",
		`"ACME"."PROD"."DOCS"`:  "acme-prod.snowflakecomputing.com",
		"acme-prod":             "acme-prod.snowflakecomputing.com",
		"xy12345.eu-west-2.aws": "xy12345.eu-west-2.aws.snowflakecomputing.com",
		"ACME-PROD.privatelink.snowflakecomputing.com": "acme-prod.snowflakecomputing.com",
	} {
		if got, ok := SnowflakeAccount(ident); !ok || got != want {
			t.Errorf("SnowflakeAccount(%q) = %q, %v; want %q", ident, got, ok, want)
		}
	}
	if h := SnowflakeHost("xy12345.eu-west-2.privatelink.snowflakecomputing.com"); h != "xy12345.eu-west-2.privatelink.snowflakecomputing.com" {
		t.Errorf("a locator URL keeps its labels: %q", h)
	}
}
