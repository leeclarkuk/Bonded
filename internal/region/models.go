package region

import "strings"

// Bedrock cross-region inference profiles start with a geography. A
// request to one can run in any region of that geography, whichever
// regional endpoint it is sent to; a global profile can run in any
// commercial region.
var bedrockGeographies = map[string]Location{
	"us":     {Country: "US"},
	"us-gov": {Country: "US"},
	"eu":     {Country: "EU"},
	"apac":   {Country: "APAC"},
	"jp":     {Country: "JP"},
	"au":     {Country: "AU"},
	"global": {Country: "GLOBAL"},
}

// Bedrock model providers, the first part of an in-region model ID
// ("anthropic.claude-...").
var bedrockProviders = map[string]bool{
	"amazon": true, "anthropic": true, "ai21": true, "cohere": true, "deepseek": true,
	"meta": true, "mistral": true, "openai": true, "qwen": true, "stability": true,
	"twelvelabs": true, "writer": true,
}

// BedrockModel reads a Bedrock model ID or inference profile ARN. With
// profile false the model runs in the region it is called in. With
// profile true it runs at loc; unresolved says why when loc is unknown.
func BedrockModel(id string) (loc Location, profile bool, unresolved string) {
	if strings.HasPrefix(id, "arn:") {
		parts := strings.SplitN(id, ":", 6)
		if len(parts) < 6 {
			return Location{}, true, "not a Bedrock ARN"
		}
		typ, rest, _ := strings.Cut(parts[5], "/")
		switch typ {
		case "foundation-model":
			return Location{}, false, ""
		case "inference-profile":
			id = rest
		case "application-inference-profile":
			return Location{}, true, "an application inference profile runs where the profile it copies does, which the ARN doesn't say"
		default:
			return Location{}, true, "Bedrock ARN of an unknown type " + typ
		}
	}
	base, _, _ := strings.Cut(id, ":")
	labels := strings.Split(base, ".")
	if len(labels) < 3 || bedrockProviders[labels[0]] {
		return Location{}, false, ""
	}
	if l, ok := bedrockGeographies[labels[0]]; ok {
		return l, true, ""
	}
	return Location{}, true, "inference profile geography " + labels[0] + " is not one Bonded knows"
}
