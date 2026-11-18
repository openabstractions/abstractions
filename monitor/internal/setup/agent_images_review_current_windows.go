package setup

import "context"

// currentAgentImageForReview returns the held helper as it is: Windows keeps
// no per-account helper copy to bring up to date.
func currentAgentImageForReview(_ context.Context, _ string, _ AgentParty, held *AgentImage, _ *AgentImage) (*AgentImage, error) {
	return held, nil
}
