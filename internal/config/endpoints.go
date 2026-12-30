package config

import "fmt"

const (
	EnvProd  = "prod"
	EnvDev   = "dev"
	EnvLocal = "local"
)

type Endpoints struct {
	APIURL  string
	AuthURL string
	AppURL  string
	OTLPURL string
	MCPURL  string
}

var environments = map[string]Endpoints{
	EnvProd: {
		APIURL:  "https://api.terma.ai",
		AuthURL: "https://auth.terma.ai",
		AppURL:  "https://terma.ai",
		OTLPURL: "https://otel.terma.ai",
		MCPURL:  "https://mcp.terma.ai/mcp",
	},
	EnvDev: {
		APIURL:  "https://api-dev.terma.ai",
		AuthURL: "https://auth-dev.terma.ai",
		AppURL:  "https://dev.terma.ai",
		OTLPURL: "https://otel-dev.terma.ai",
		MCPURL:  "https://mcp-dev.terma.ai/mcp",
	},
	EnvLocal: {
		APIURL:  "https://api-dev.terma.ai",
		AuthURL: "https://auth-dev.terma.ai",
		AppURL:  "http://localhost:3000",
		OTLPURL: "https://otel-dev.terma.ai",
		MCPURL:  "https://mcp-dev.terma.ai/mcp",
	},
}

const (
	DefaultAPIURL  = "https://api.terma.ai"
	DefaultAuthURL = "https://auth.terma.ai"
	DefaultAppURL  = "https://terma.ai"
	DefaultOTLPURL = "https://otel.terma.ai"
	DefaultMCPURL  = "https://mcp.terma.ai/mcp"
)

func IsTermaOTLP(endpoint string) bool {
	for _, e := range environments {
		if endpoint == e.OTLPURL {
			return true
		}
	}
	return false
}

func EndpointsFor(env string) (Endpoints, error) {
	if env == "" {
		env = EnvProd
	}
	e, ok := environments[env]
	if !ok {
		return Endpoints{}, fmt.Errorf("unknown environment %q (want %s, %s or %s)", env, EnvProd, EnvDev, EnvLocal)
	}
	return e, nil
}
