package agents

type Launched interface {
	Agent
	LaunchCommand() string
	LaunchEnv(cfg RelayConfig) (set map[string]string, unset []string)
}
