package check

import (
	"reflect"
	"strings"
	"testing"
)

func TestModels(t *testing.T) {
	rep := runOn(t, "../../testdata/models")
	want := []string{
		"Egress Bedrock eu.anthropic.claude-sonnet-4-5-20250929-v1:0",
		"Egress Bedrock global.anthropic.claude-sonnet-4-5-20250929-v1:0",
		"Egress api.openai.com",
		"Unresolved mcp.crm.example.com",
	}
	if got := tos(rep); !reflect.DeepEqual(got, want) {
		t.Fatalf("findings = %v\nwant %v", got, want)
	}
	if len(rep.Warnings) != 0 {
		t.Errorf("warnings = %v", rep.Warnings)
	}
}

const bedrockBackend = `apiVersion: aigateway.envoyproxy.io/v1beta1
kind: AIServiceBackend
metadata: {name: bedrock, namespace: app}
spec:
  schema: {name: AWSBedrock}
  backendRef: {name: bedrock, kind: Backend, group: gateway.envoyproxy.io}
---
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: Backend
metadata: {name: bedrock, namespace: app}
spec:
  endpoints: [{fqdn: {hostname: bedrock-runtime.eu-west-2.amazonaws.com, port: 443}}]
---
`

func route(rule string) string {
	return "apiVersion: aigateway.envoyproxy.io/v1beta1\nkind: AIGatewayRoute\nmetadata: {name: r, namespace: app}\nspec:\n  rules:\n    - " + rule + "\n---\n"
}

func litellm(params string) string {
	return "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: cfg, namespace: app}\ndata:\n  config.yaml: |\n    model_list:\n      - model_name: m\n        litellm_params: " + params + "\n---\n" +
		"apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: proxy, namespace: app}\nspec:\n  template:\n    spec:\n" +
		"      containers: [{name: c, image: i}]\n      volumes: [{name: c, configMap: {name: cfg}}]\n---\n"
}

func TestModelRules(t *testing.T) {
	for _, c := range []struct {
		name, body string
		want       []string
	}{
		{"client chooses the Bedrock model", bedrockBackend + route("backendRefs: [{name: bedrock}]"),
			[]string{"Unresolved AIServiceBackend/app/bedrock (model chosen by the client)"}},
		{"in-region model", bedrockBackend + route(`matches: [{headers: [{name: x-ai-eg-model, value: "anthropic.claude-sonnet-4-5-20250929-v1:0"}]}]
      backendRefs: [{name: bedrock}]`), nil},
		{"model override to a profile", bedrockBackend + route(`matches: [{headers: [{name: x-ai-eg-model, value: claude}]}]
      backendRefs: [{name: bedrock, modelNameOverride: "us.anthropic.claude-sonnet-4-5-20250929-v1:0"}]`),
			[]string{"Egress Bedrock us.anthropic.claude-sonnet-4-5-20250929-v1:0"}},
		{"backend missing", route("backendRefs: [{name: nowhere}]"), []string{"Unresolved AIServiceBackend/app/nowhere"}},
		{"self-hosted with no Service", `apiVersion: aigateway.envoyproxy.io/v1beta1
kind: AIServiceBackend
metadata: {name: local, namespace: app}
spec: {schema: {name: OpenAI}, backendRef: {name: local, kind: Backend, group: gateway.envoyproxy.io}}
---
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: Backend
metadata: {name: local, namespace: app}
spec: {endpoints: [{fqdn: {hostname: vllm.app.svc.cluster.local, port: 8000}}]}
---
` + route("backendRefs: [{name: local}]"), []string{"Unresolved Service/app/vllm"}},
		{"LiteLLM Vertex global", litellm("{model: vertex_ai/gemini-2.5-pro, vertex_location: global}"), []string{"Egress aiplatform.googleapis.com (global)"}},
		{"LiteLLM Bedrock with no region", litellm("{model: bedrock/anthropic.claude-sonnet-4-5-20250929-v1:0}"),
			[]string{"Unresolved LiteLLM bedrock/anthropic.claude-sonnet-4-5-20250929-v1:0"}},
		{"LiteLLM Bedrock ARN profile", litellm(`{model: "bedrock/converse/arn:aws:bedrock:eu-west-2:1:inference-profile/eu.anthropic.claude-sonnet-4-5-20250929-v1:0", aws_region_name: eu-west-2}`),
			[]string{"Egress Bedrock arn:aws:bedrock:eu-west-2:1:inference-profile/eu.anthropic.claude-sonnet-4-5-20250929-v1:0"}},
		{"LiteLLM provider default", litellm("{model: anthropic/claude-sonnet-4-5}"), []string{"Egress api.anthropic.com"}},
		{"LiteLLM unknown provider", litellm("{model: someprovider/model-x}"), []string{"Unresolved LiteLLM someprovider/model-x"}},
		{"LiteLLM api_base from a Secret", litellm("{model: azure/gpt-4o, api_base: os.environ/AZURE_API_BASE}"), []string{"Unresolved LiteLLM azure/gpt-4o"}},
		{"SDK base URL from a Secret", app("a", "{name: OPENAI_BASE_URL, valueFrom: {secretKeyRef: {name: s, key: url}}}, {name: OPENAI_API_KEY, value: k}", ""),
			[]string{"Unresolved env OPENAI_BASE_URL in Deployment/app/a"}},
		{"SDK base URL in the UK", app("a", "{name: OPENAI_BASE_URL, value: \"https://bedrock-runtime.eu-west-2.amazonaws.com/openai/v1\"}, {name: OPENAI_API_KEY, value: k}", ""), nil},
	} {
		if got := tos(otelFixture(t, c.body)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: findings = %v, want %v", c.name, got, c.want)
		}
	}
}

// A route is a starting point only in the boundary's scope.
func TestRouteScope(t *testing.T) {
	body := strings.ReplaceAll(bedrockBackend+route("backendRefs: [{name: bedrock}]"), "namespace: app", "namespace: elsewhere")
	if got := tos(otelFixture(t, body)); len(got) != 1 || !strings.HasPrefix(got[0], "Unresolved scope") {
		t.Fatalf("a route outside the scope should not be followed: %v", got)
	}
}
