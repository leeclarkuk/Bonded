// Package region places things on a map: cloud regions, the countries they
// sit in, and the hosts that give their region away in their name.
package region

import (
	"fmt"
	"sort"
	"strings"
)

// Location is where something is. Region is a cloud region
// ("aws/eu-west-2") and may be empty when only the jurisdiction is known.
// Country is an ISO code, or "EU" for somewhere in the EU that Bonded
// can't pin to one country.
type Location struct {
	Region  string `json:"region,omitempty"`
	Country string `json:"country,omitempty"`
}

// Known reports whether anything is known about l.
func (l Location) Known() bool { return l.Region != "" || l.Country != "" }

func (l Location) String() string {
	if l.Region == "" && l.Country == "GLOBAL" {
		return "any region"
	}
	switch {
	case l.Region != "" && l.Country != "":
		return l.Region + " (" + l.Country + ")"
	case l.Region != "":
		return l.Region
	case l.Country != "":
		return l.Country
	}
	return "unknown"
}

// providers Bonded knows, and the country of each region it knows.
var countries = map[string]map[string]string{
	"aws": {
		"eu-west-2": "GB", "eu-west-1": "IE", "eu-west-3": "FR", "eu-central-1": "DE",
		"eu-central-2": "CH", "eu-north-1": "SE", "eu-south-1": "IT", "eu-south-2": "ES",
		"us-east-1": "US", "us-east-2": "US", "us-west-1": "US", "us-west-2": "US",
		"us-gov-east-1": "US", "us-gov-west-1": "US",
		"ca-central-1": "CA", "ap-southeast-2": "AU", "ap-northeast-1": "JP",
		"ap-southeast-1": "SG", "ap-south-1": "IN", "sa-east-1": "BR",
	},
	"azure": {
		"uksouth": "GB", "ukwest": "GB", "northeurope": "IE", "westeurope": "NL",
		"francecentral": "FR", "germanywestcentral": "DE", "swedencentral": "SE",
		"switzerlandnorth": "CH", "eastus": "US", "eastus2": "US", "westus": "US",
		"westus2": "US", "westus3": "US", "centralus": "US", "southcentralus": "US",
		"northcentralus": "US", "canadacentral": "CA", "australiaeast": "AU", "japaneast": "JP",
	},
	"gcp": {
		"europe-west2": "GB", "europe-west1": "BE", "europe-west3": "DE", "europe-west4": "NL",
		"europe-west9": "FR", "europe-north1": "FI", "europe-west6": "CH",
		"us-central1": "US", "us-east1": "US", "us-east4": "US", "us-east5": "US",
		"us-west1": "US", "us-west2": "US", "us-west4": "US",
		"northamerica-northeast1": "CA", "australia-southeast1": "AU", "asia-northeast1": "JP",
	},
	"oci": {
		"uk-london-1": "GB", "uk-cardiff-1": "GB", "eu-frankfurt-1": "DE",
		"eu-amsterdam-1": "NL", "us-ashburn-1": "US", "us-phoenix-1": "US",
	},
}

// Cloud returns the location of a region in a provider. A region Bonded
// doesn't know keeps its name but has no country, so only a boundary that
// lists it by name contains it.
func Cloud(provider, name string) (Location, error) {
	provider, name = strings.ToLower(provider), strings.ToLower(name)
	regions, ok := countries[provider]
	if !ok {
		return Location{}, fmt.Errorf("unknown cloud provider %q (want aws, azure, gcp or oci)", provider)
	}
	if name == "" {
		return Location{}, fmt.Errorf("%s region is empty", provider)
	}
	return Location{Region: provider + "/" + name, Country: regions[name]}, nil
}

// Parse reads "provider/region" or a country code.
func Parse(s string) (Location, error) {
	if p, r, ok := strings.Cut(s, "/"); ok {
		return Cloud(p, r)
	}
	if len(s) == 2 && strings.ToUpper(s) == s && s != strings.ToLower(s) {
		return Location{Country: s}, nil
	}
	return Location{}, fmt.Errorf("%q is neither provider/region (aws/eu-west-2) nor an ISO country code (GB)", s)
}

// Boundary is a set of allowed regions and countries.
type Boundary struct {
	regions   map[string]bool
	countries map[string]bool
}

// NewBoundary parses each entry with Parse.
func NewBoundary(entries []string) (*Boundary, error) {
	if len(entries) == 0 {
		return nil, fmt.Errorf("no regions given")
	}
	b := &Boundary{regions: map[string]bool{}, countries: map[string]bool{}}
	for _, e := range entries {
		l, err := Parse(e)
		if err != nil {
			return nil, err
		}
		if l.Region != "" {
			b.regions[l.Region] = true
		} else {
			b.countries[l.Country] = true
		}
	}
	return b, nil
}

// Contains reports whether l is inside the boundary. A location known
// only by country is inside when that country is allowed; "EU" never
// matches a single country.
func (b *Boundary) Contains(l Location) bool {
	if l.Region != "" && b.regions[l.Region] {
		return true
	}
	return l.Country != "" && b.countries[l.Country]
}

func (b *Boundary) String() string {
	var out []string
	for r := range b.regions {
		out = append(out, r)
	}
	for c := range b.countries {
		out = append(out, c)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}
