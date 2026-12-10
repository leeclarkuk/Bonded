package check

import (
	"regexp"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/leeclarkuk/Bonded/internal/flow"
	"github.com/leeclarkuk/Bonded/internal/region"
	"github.com/leeclarkuk/Bonded/internal/terraform"
)

var snowflakeURL = regexp.MustCompile(`[a-z0-9][a-z0-9_.\-]*\.snowflakecomputing\.com`)

// snowflake follows data into Snowflake and on from there. A workload
// reaches an account through its connection settings; the Terraform
// that manages the accounts says where each one replicates, shares and
// stages its data. An account is named by its org-account URL, so the
// two meet at the same node.
func snowflake(s *Stack) {
	for _, o := range s.In.Objects {
		if !isWorkload(o) {
			continue
		}
		from := ID(o, s.NS(o))
		linked := map[string]bool{}
		link := func(to, via string) {
			if !linked[to] {
				linked[to] = true
				_ = s.Graph.Connect(from, to, flow.All, via)
			}
		}
		env, set := s.envOf(o)
		for _, k := range []string{"SNOWFLAKE_ACCOUNT", "SNOWFLAKE_HOST"} {
			switch {
			case env[k] != "":
				if h, ok := region.SnowflakeAccount(env[k]); ok {
					link(s.Host(h), "env "+k)
				}
			case set[k]:
				id := "env " + k + " in " + from
				s.Graph.Add(flow.Node{ID: id, Unresolved: "set from a Secret or ConfigMap, so the account isn't in the manifests"})
				link(id, "env "+k)
			}
		}
		for _, st := range s.configOf(o).settings {
			for _, h := range snowflakeURL.FindAllString(strings.ToLower(st.text), -1) {
				link(s.Host(h), st.where)
			}
		}
	}
	st := s.cloudStorage()
	for _, m := range s.In.Terraform {
		s.snowflakeModule(m, st)
	}
}

// accounts returns the account each snowflake provider block connects
// to, by alias, and its organization.
func (s *Stack) accounts(m *terraform.Module) (map[string]string, map[string]string) {
	hosts, orgs := map[string]string{}, map[string]string{}
	for _, p := range m.Providers {
		if p.Type != "snowflake" {
			continue
		}
		org, okOrg := p.Str("organization_name")
		name, okName := p.Str("account_name")
		if okOrg {
			orgs[p.Name] = org
		}
		var h string
		switch acct, okAcct := p.Str("account"); {
		case okOrg && okName:
			h, _ = region.SnowflakeAccount(org + "." + name)
		case okAcct:
			h, _ = region.SnowflakeAccount(acct)
		}
		if host, ok := p.Str("host"); ok {
			if h == "" {
				h = region.SnowflakeHost(host)
			} else if l, why, ok := region.Host(region.SnowflakeHost(host)); ok {
				// A privatelink host can carry the region the account
				// name doesn't.
				s.Graph.Add(flow.Node{ID: h, Loc: l, Why: why + " in the provider's host"})
			}
		}
		if h != "" {
			hosts[p.Name] = h
		}
	}
	return hosts, orgs
}

// alias is the provider alias a resource uses.
func alias(r *terraform.Block) string {
	_, a, _ := strings.Cut(r.Ref("provider"), ".")
	return a
}

// dataObjects are the object types whose replication copies data.
var dataObjects = map[string]bool{"DATABASES": true, "SHARES": true, "LISTINGS": true}

func (s *Stack) snowflakeModule(m *terraform.Module, st storageIndex) {
	hosts, orgs := s.accounts(m)
	account := func(r *terraform.Block) string {
		if h, ok := hosts[alias(r)]; ok {
			return s.Host(h)
		}
		id := "Snowflake account of " + r.Address()
		s.Graph.Add(flow.Node{ID: id, Unresolved: "its snowflake provider block names no account Bonded can read"})
		return id
	}
	to := func(r *terraform.Block, ident string) string {
		if h, ok := region.SnowflakeAccount(ident); ok {
			return s.Host(h)
		}
		id := r.Address() + " " + ident
		s.Graph.Add(flow.Node{ID: id, Unresolved: "not an account identifier Bonded can read"})
		return id
	}
	unknown := func(r *terraform.Block, what string) string {
		id := r.Address() + " " + what
		s.Graph.Add(flow.Node{ID: id, Unresolved: what + " isn't known from the configuration alone"})
		return id
	}
	link := func(from, to string, r *terraform.Block) { _ = s.Graph.Link(from, to, flow.All, r.Address()) }

	// Accounts the configuration creates say where they are.
	for _, r := range m.Resources {
		if r.Type != "snowflake_account" {
			continue
		}
		name, ok := r.Str("name")
		org, okOrg := orgs[alias(r)]
		if !ok || !okOrg {
			continue
		}
		h, _ := region.SnowflakeAccount(org + "." + name)
		if id, ok := r.Str("region"); ok {
			if l, err := region.SnowflakeRegion(id); err == nil {
				s.Graph.Add(flow.Node{ID: s.Host(h), Loc: l, Why: r.Address() + " region"})
			}
		} else if n, ok := s.Graph.Node(account(r)); ok && n.Loc.Known() {
			s.Graph.Add(flow.Node{ID: s.Host(h), Loc: n.Loc, Why: r.Address() + ", in the region of the account that creates it"})
		}
	}

	for _, r := range m.Resources {
		switch r.Type {
		case "snowflake_failover_group", "snowflake_replication_group":
			types, ok := r.Strs("object_types")
			carries := !ok
			for _, t := range types {
				carries = carries || dataObjects[strings.ToUpper(t)]
			}
			if !carries {
				continue
			}
			src := account(r)
			accts, complete := r.Strs("allowed_accounts")
			for _, a := range accts {
				link(src, to(r, a), r)
			}
			if !complete {
				link(src, unknown(r, "allowed_accounts"), r)
			}
		case "snowflake_failover_group_secondary", "snowflake_replication_group_secondary", "snowflake_secondary_database":
			attr := "primary"
			if r.Type == "snowflake_secondary_database" {
				attr = "as_replica_of"
			}
			p, _ := r.Prefix(attr)
			if parts := strings.Split(strings.ReplaceAll(p, `"`, ""), "."); len(parts) >= 3 {
				link(to(r, parts[0]+"."+parts[1]), account(r), r)
			} else {
				link(unknown(r, attr), account(r), r)
			}
		case "snowflake_database":
			src := account(r)
			reps, _ := r.Blocks("replication")
			for _, rep := range reps {
				targets, complete := rep.Blocks("enable_to_account")
				for _, t := range targets {
					if a, ok := t.Str("account_identifier"); ok {
						link(src, to(r, a), r)
					} else {
						link(src, unknown(r, "replication account"), r)
					}
				}
				if !complete {
					link(src, unknown(r, "replication account"), r)
				}
			}
		case "snowflake_share":
			src := account(r)
			accts, complete := r.Strs("accounts")
			for _, a := range accts {
				link(src, to(r, a), r)
			}
			if !complete {
				link(src, unknown(r, "accounts"), r)
			}
		case "snowflake_listing":
			if r.Has("share") || r.Has("application_package") {
				s.listing(r, account(r), to, unknown)
			}
		case "snowflake_stage", "snowflake_stage_external_s3", "snowflake_stage_external_s3_compatible",
			"snowflake_stage_external_gcs", "snowflake_stage_external_azure":
			if !r.Has("url") {
				continue // an internal stage keeps its files in the account
			}
			src := account(r)
			u, ok := r.Str("url")
			if !ok {
				link(src, unknown(r, "url"), r)
				continue
			}
			ap, _ := r.Str("aws_access_point_arn")
			ep, _ := r.Str("endpoint")
			link(src, s.storageTarget(st, u, ap, ep), r)
		case "snowflake_external_volume":
			src := account(r)
			locs, complete := r.Blocks("storage_location")
			for _, l := range locs {
				u, ok := l.Str("storage_base_url")
				if !ok {
					link(src, unknown(r, "storage_base_url"), r)
					continue
				}
				ap, _ := l.Str("storage_aws_access_point_arn")
				ep, _ := l.Str("storage_endpoint")
				link(src, s.storageTarget(st, u, ap, ep), r)
			}
			if !complete {
				link(src, unknown(r, "storage_location"), r)
			}
		}
	}
}

// listing follows a listing to the accounts and regions its manifest
// targets. Outside the provider's region Snowflake fulfils it by
// replicating the data there.
func (s *Stack) listing(r *terraform.Block, src string, to func(*terraform.Block, string) string, unknown func(*terraform.Block, string) string) {
	link := func(t string) { _ = s.Graph.Link(src, t, flow.All, r.Address()) }
	ms, _ := r.Blocks("manifest")
	for _, m := range ms {
		text, ok := m.Str("from_string")
		if !ok {
			link(unknown(r, "manifest"))
			continue
		}
		var man struct {
			Targets struct {
				Accounts []string `json:"accounts"`
				Regions  []string `json:"regions"`
			} `json:"targets"`
		}
		if err := yaml.Unmarshal([]byte(text), &man); err != nil {
			link(unknown(r, "manifest"))
			continue
		}
		for _, a := range man.Targets.Accounts {
			link(to(r, a))
		}
		for _, id := range man.Targets.Regions {
			nid := "Snowflake region " + id
			if l, err := region.SnowflakeRegion(id); err == nil {
				s.Graph.Add(flow.Node{ID: nid, Loc: l, Why: "listing target region"})
			} else {
				s.Graph.Add(flow.Node{ID: nid, Unresolved: "not a Snowflake region ID Bonded can read"})
			}
			link(nid)
		}
	}
}

// storageIndex places buckets and storage accounts the Terraform creates.
type storageIndex map[string]flow.Node

// cloudStorage reads the S3 buckets, Google Cloud Storage buckets and
// Azure storage accounts in the Terraform, keyed by the URL a stage
// names them with.
func (s *Stack) cloudStorage() storageIndex {
	out := storageIndex{}
	add := func(key string, l region.Location, why string) {
		if _, dup := out[key]; !dup && l.Known() {
			out[key] = flow.Node{ID: key, Loc: l, Why: why}
		}
	}
	for _, m := range s.In.Terraform {
		awsRegion := map[string]string{}
		for _, p := range m.Providers {
			if r, ok := p.Str("region"); ok && p.Type == "aws" {
				awsRegion[p.Name] = r
			}
		}
		for _, r := range m.Resources {
			switch r.Type {
			case "aws_s3_bucket":
				name, ok := r.Str("bucket")
				if !ok {
					continue
				}
				reg, ok := r.Str("region") // the AWS provider sets it per resource since v6
				if !ok {
					reg, ok = awsRegion[alias(r)]
				}
				if l, err := region.Cloud("aws", reg); ok && err == nil {
					add("s3://"+strings.ToLower(name), l, r.Address())
				}
			case "google_storage_bucket":
				name, ok1 := r.Str("name")
				loc, ok2 := r.Str("location")
				if ok1 && ok2 {
					add("gcs://"+strings.ToLower(name), gcsLocation(loc), r.Address())
				}
			case "azurerm_storage_account":
				name, ok1 := r.Str("name")
				loc, ok2 := r.Str("location")
				if l, err := region.Cloud("azure", strings.ReplaceAll(loc, " ", "")); ok1 && ok2 && err == nil {
					add(strings.ToLower(name)+".blob.core.windows.net", l, r.Address())
				}
			}
		}
	}
	return out
}

// gcsLocation reads a bucket location: a region, or the EU, US and ASIA
// multi-regions. A dual region is left unplaced.
func gcsLocation(loc string) region.Location {
	switch l := strings.ToLower(loc); {
	case l == "eu":
		return region.Location{Country: "EU"}
	case l == "us":
		return region.Location{Country: "US"}
	case l == "asia":
		return region.Location{Country: "APAC"}
	case strings.Contains(l, "-"):
		if r, err := region.Cloud("gcp", l); err == nil {
			return r
		}
	}
	return region.Location{}
}

var bucketOf = regexp.MustCompile(`^(s3a?|gcs|azure)://([^/]+)`)

// storageTarget places the cloud storage a stage or external volume
// URL names: a bucket in the manifests or the Terraform, or the region in
// an S3 access point ARN. Anything else is Unresolved.
func (s *Stack) storageTarget(st storageIndex, url, accessPoint, endpoint string) string {
	if endpoint != "" {
		return s.Host(endpoint) // S3-compatible storage, placed by its endpoint
	}
	m := bucketOf.FindStringSubmatch(strings.ToLower(url))
	if m == nil {
		id := url
		s.Graph.Add(flow.Node{ID: id, Unresolved: "not a storage URL Bonded can read"})
		return id
	}
	scheme, name := m[1], m[2]
	switch scheme {
	case "s3", "s3a":
		if s.buckets != nil {
			if b, ok := s.buckets.byName[name]; ok {
				return b.id
			}
		}
		id := "s3://" + name
		if n, ok := st[id]; ok {
			s.Graph.Add(n)
			return id
		}
		if l, ok := arnRegion(accessPoint); ok {
			s.Graph.Add(flow.Node{ID: id, Loc: l, Why: "S3 access point ARN"})
			return id
		}
		s.Graph.Add(flow.Node{ID: id, Unresolved: "bucket not in the manifests or the Terraform, so its region is unknown"})
		return id
	case "gcs":
		id := "gcs://" + name
		if n, ok := st[id]; ok {
			s.Graph.Add(n)
			return id
		}
		s.Graph.Add(flow.Node{ID: id, Unresolved: "bucket not in the Terraform, or its location is a dual region"})
		return id
	}
	if n, ok := st[name]; ok {
		s.Graph.Add(n)
		return name
	}
	return s.Host(name)
}
