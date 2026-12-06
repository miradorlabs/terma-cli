package servinghost

import (
	"net/url"
	"regexp"
	"strings"
)

type Kind int

const (
	Other Kind = iota
	Anthropic
	OpenAI
	Bedrock
	Vertex
	Azure
	AnthropicAWS
	AnthropicGoogleCloud
	GooglePSC
)

const (
	awsRegion  = `[a-z]{2,4}(?:-[a-z]{2,5})?-[a-z]+-\d+`
	gcpRegion  = `[a-z]+(?:-[a-z]+\d+)?`
	awsDomains = `(?:amazonaws\.(?:com(?:\.cn)?|eu)|api\.aws|c2s\.ic\.gov|sc2s\.sgov\.gov|cloud\.adc-e\.uk|csp\.hci\.ic\.gov)`
)

var (
	bedrock      = awsHost(`bedrock(?:-runtime|-mantle)?`)
	anthropicAWS = awsHost(`aws-external-anthropic`)
	vertex       = regexp.MustCompile(`^(?:aiplatform|` + gcpRegion + `-aiplatform|aiplatform\.` + gcpRegion + `\.rep)\.googleapis\.com$`)
	googleCloud  = regexp.MustCompile(`^(?:claude|claude\.` + gcpRegion + `\.rep)\.googleapis\.com$`)
	googlePSC    = regexp.MustCompile(`^[a-z0-9-]+\.p\.googleapis\.com$`)
	azure        = regexp.MustCompile(`^[a-z0-9-]{2,64}\.(?:services\.ai|cognitiveservices|openai)\.azure\.(?:com|us|cn)$`)
)

func Of(raw string) (Kind, bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return Other, false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	switch {
	case host == "":
		return Other, false
	case host == "api.anthropic.com":
		return Anthropic, true
	case host == "api.openai.com":
		return OpenAI, true
	case bedrock.MatchString(host):
		return Bedrock, true
	case anthropicAWS.MatchString(host):
		return AnthropicAWS, true
	case vertex.MatchString(host):
		return Vertex, true
	case googleCloud.MatchString(host):
		return AnthropicGoogleCloud, true
	case googlePSC.MatchString(host):
		return GooglePSC, true
	case azure.MatchString(host):
		return Azure, true
	}
	return Other, true
}

func awsHost(service string) *regexp.Regexp {
	return regexp.MustCompile(`^(?:vpce-[a-z0-9-]+\.)?` + service + `(?:-fips)?\.` + awsRegion + `\.(?:vpce\.)?` + awsDomains + `$`)
}
